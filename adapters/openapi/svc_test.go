package openapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/internal/testkit"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/model"
)

// The svc API: teams, and services that point at them. A service's owner is an
// embedded object (a $ref in its schema), its maintainer a bare id, and it may
// be listed by two routes, which are two views of one kind.
func svcMapping(ns string) string {
	return fmt.Sprintf(`apiVersion: bearing/v1alpha1
kind: AdapterMapping
metadata: {name: svc}
spec:
  namespace: %s
  version: 0.2.0
  key_namespace: svc
  kinds:
    - name: Team
      routes: [{path: /teams, items: data}]
      key: {key_type: team, parts: [{field: id}]}
      fields: [{path: name}]
    - name: Service
      routes:
        - path: /services
          items: data
          paging: {style: link_header}
        - path: /services/minimal
          items: data
      key: {key_type: service, parts: [{field: id}]}
      fields:
        - path: name
        - path: tags[]
          name: tags
        - name: port
          type: float
      references:
        - {name: owner, field: owner, target_kind: Team, style: embedded}
        - {name: maintainer, field: owner_id, target_kind: Team, style: guessed}
        - {name: calls, target_kind: Service, qualifiers: [port]}
  suggestions:
    - {term: Service, predicate: broader, object: Component}
`, ns)
}

// svcSpec describes what each view of a service carries: the full view has
// the owner, the minimal one does not.
const svcSpec = `{"openapi":"3.0.0","components":{"schemas":{}},"paths":{
 "/services":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"properties":{"data":{"type":"array","items":{"properties":{
   "id":{},"name":{},"tags":{"type":"array","items":{"type":"string"}},"owner":{"properties":{"id":{},"name":{}}},"owner_id":{},"secret":{}}}}}}}}}}},
 "/services/minimal":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"properties":{"data":{"type":"array","items":{"properties":{
   "id":{},"name":{}}}}}}}}}}}}}}}`

// svcServer serves the svc API and records what it was sent.
type svcServer struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []*http.Request
}

func newSvc(t *testing.T, h http.HandlerFunc) *svcServer {
	t.Helper()
	s := &svcServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.reqs = append(s.reqs, r)
		s.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *svcServer) requests() []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*http.Request(nil), s.reqs...)
}

func writeBody(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body)) //nolint:gosec // G705: a test server answering with a fixed body
}

const (
	svcSecret = "svc-secret-canary-5e1d" //nolint:gosec // G101: a canary
)

func svcHandler(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/teams":
		writeBody(w, `{"data":[{"id":"t1","name":"Payments"},{"id":"t9","name":"Ghost"}]}`)
	case "/services":
		writeBody(w, `{"data":[
		  {"id":1,"name":"api","tags":["a","b"],"owner":{"id":"t1","name":"Payments"},"secret":"`+svcSecret+`"},
		  {"id":2,"name":"web","owner":{"name":"NoKey"},"owner_id":"a/b"},
		  {"id":3,"name":"jobs","owner_id":"t9","unknown_field":"x"},
		  {"id":4,"name":"both","owner":{"id":"t1"},"owner_id":"t1"}]}`)
	case "/services/minimal":
		writeBody(w, `{"data":[{"id":1,"name":"api-minimal"}]}`)
	default:
		http.NotFound(w, r)
	}
}

func svcRig(t *testing.T, ns string, h http.HandlerFunc) (*Adapter, Config, *svcServer) {
	t.Helper()
	srv := newSvc(t, h)
	a := openDir(t, adapterDir(t, svcMapping(ns), svcSpec), func(a *Adapter) { a.HTTP = srv.Client() })
	return a, Config{BaseURL: srv.URL, TokenEnv: "TEST_TOKEN"}, srv
}

func relationsOf(o interface {
	GetData() *modelv1alpha1.ObservationData
},
) map[string][]*modelv1alpha1.Relation {
	out := map[string][]*modelv1alpha1.Relation{}
	for _, r := range o.GetData().GetRelations() {
		out[r.GetType()] = append(out[r.GetType()], r)
	}
	return out
}

func TestAnEmbeddedRefIsAssertedOnlyWithTheTargetsKeyAndAGuessedOneGoesOutProposed(t *testing.T) {
	t.Parallel()
	const ns = "io.test.refs"
	a, cfg, _ := svcRig(t, ns, svcHandler)
	obs, _ := syncAll(t, a, cfg)
	byKey := map[string]map[string][]*modelv1alpha1.Relation{}
	for _, o := range obs {
		k := o.GetData().GetEntity().GetKey()
		if byKey[k] == nil {
			byKey[k] = map[string][]*modelv1alpha1.Relation{}
		}
		for typ, rs := range relationsOf(o) { // a key seen in two views merges
			byKey[k][typ] = append(byKey[k][typ], rs...)
		}
	}
	// An owner with the target's key: asserted.
	owner := byKey["svc:service/1"][ns+":owner"]
	if len(owner) != 1 || owner[0].GetTo() != "svc:team/t1" || owner[0].ConfidencePpm != nil {
		t.Errorf("service 1 owner = %v, want one relation to svc:team/t1", owner)
	}
	// An owner object that lacks the key is no reference at all.
	if got := byKey["svc:service/2"]; len(got[ns+":owner"]) != 0 {
		t.Errorf("service 2 relations = %v, want none: its owner has no id", got)
	}
	// owner_id is a guess from a name: it goes out proposed, so the store
	// never answers ownership from it. One that cannot be a key is dropped.
	for k, team := range map[string]string{"svc:service/3": "svc:team/t9", "svc:service/4": "svc:team/t1"} {
		got := byKey[k][ns+":maintainer"]
		if len(got) != 1 || !got[0].GetProposed() || got[0].GetTo() != team {
			t.Errorf("%s maintainer = %v, want one proposed relation to %s", k, got, team)
		}
	}
	if owner[0].GetProposed() {
		t.Errorf("service 1 owner is proposed, want it asserted: it carries the target's key")
	}
	if got := byKey["svc:service/2"][ns+":maintainer"]; len(got) != 0 {
		t.Errorf("service 2 maintainer = %v, want none: a/b cannot be a key", got)
	}
	if n := labelCount(t, ns+":Service", "owner_id"); n != 1 {
		t.Errorf("dropped owner_id fields = %d, want 1 (service 2)", n)
	}
}

func TestNoCoreTermIsEmittedAndViewsMergeIntoOneKind(t *testing.T) {
	t.Parallel()
	const ns = "io.test.views"
	a, cfg, _ := svcRig(t, ns, svcHandler)
	obs, _ := syncAll(t, a, cfg)
	var api int
	for _, o := range obs {
		d := o.GetData()
		terms := []string{d.GetEntity().GetKind()}
		for name := range d.GetEntity().GetAttributes() {
			terms = append(terms, name)
		}
		for _, r := range d.GetRelations() {
			terms = append(terms, r.GetType())
		}
		for _, p := range d.GetSnapshots() {
			terms = append(terms, p.GetPredicates()...)
		}
		for _, term := range terms {
			if !strings.HasPrefix(term, ns+":") {
				t.Errorf("observation %s carries %q, which is not in %s", d.GetEntity().GetKey(), term, ns)
			}
		}
		if o.GetModuleVersion() != "0.2.0" {
			t.Errorf("module_version = %q, want the mapping's 0.2.0", o.GetModuleVersion())
		}
		if d.GetEntity().GetKey() == "svc:service/1" {
			api++
		}
	}
	// /services and /services/minimal both list service 1: one key, one kind.
	if api != 2 {
		t.Errorf("service 1 was observed %d times, want 2 (once per view, one key)", api)
	}
	mod := a.Module()
	kinds := map[string]int{}
	for _, term := range mod.GetTerms() {
		if strings.Contains(term.GetName(), ":") {
			t.Errorf("module term %q is not bare", term.GetName())
		}
		if term.GetType() == modelv1alpha1.TermType_TERM_TYPE_KIND {
			kinds[term.GetName()]++
		}
	}
	if len(kinds) != 2 || kinds["Service"] != 1 || kinds["Team"] != 1 {
		t.Errorf("module kinds = %v, want Team and Service once each despite two Service views", kinds)
	}
}

func TestDescribePublishesTheModuleBuiltFromTheMappingAndItsSuggestions(t *testing.T) {
	t.Parallel()
	const ns = "io.test.module"
	a, _, _ := svcRig(t, ns, svcHandler)
	mod := a.Module()
	if mod.GetNamespace() != ns || mod.GetVersion() != "0.2.0" {
		t.Errorf("module = %s %s, want %s 0.2.0", mod.GetNamespace(), mod.GetVersion(), ns)
	}
	got := map[string]*adapterv1alpha1.VocabularyTerm{}
	for _, term := range mod.GetTerms() {
		got[term.GetName()] = term
	}
	for name, typ := range map[string]modelv1alpha1.TermType{
		"Team": modelv1alpha1.TermType_TERM_TYPE_KIND, "Service": modelv1alpha1.TermType_TERM_TYPE_KIND,
		"name": modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE, "tags": modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE, "port": modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE,
		"owner": modelv1alpha1.TermType_TERM_TYPE_RELATION, "maintainer": modelv1alpha1.TermType_TERM_TYPE_RELATION, "calls": modelv1alpha1.TermType_TERM_TYPE_RELATION,
	} {
		if got[name] == nil || got[name].GetType() != typ {
			t.Errorf("term %s = %v, want a %s", name, got[name], typ)
		}
	}
	if len(got) != 8 {
		t.Errorf("module has %d terms, want 8", len(got))
	}
	// One shape per name: name is a string for both kinds that list it.
	if n := got["name"]; len(n.GetDomain()) != 2 || n.GetValueType() != modelv1alpha1.ValueType_VALUE_TYPE_STRING || n.GetCardinality() != modelv1alpha1.Cardinality_CARDINALITY_ONE {
		t.Errorf("name = %v, want one string term in two kinds' domain", n)
	}
	if tg := got["tags"]; tg.GetCardinality() != modelv1alpha1.Cardinality_CARDINALITY_MANY || tg.GetConflict() != modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET {
		t.Errorf("tags = %v, want many and a set", tg)
	}
	if o := got["owner"]; len(o.GetRange()) != 1 || o.GetRange()[0] != ns+":Team" || o.GetDomain()[0] != ns+":Service" {
		t.Errorf("owner = %v, want Service to Team in full names", o)
	}
	d, err := a.Describe(t.Context())
	if err != nil || len(d.Emits) != 2 || string(d.Emits[0]) != ns+":Team" {
		t.Errorf("Describe = %+v, %v; want the two kinds in full names", d, err)
	}
	if !proto.Equal(d.Module, mod) {
		t.Errorf("Describe published module %v, want Module()'s %v", d.Module, mod)
	}
	if s := d.Suggestions; len(s) != 1 || s[0].GetSubject() != ns+":Service" || s[0].GetPredicate() != "broader" || s[0].GetObject() != "Component" ||
		s[0].GetId() != "io-test-module-service-broader-component" || s[0].GetVersion() != 1 {
		t.Errorf("Describe suggestions = %v, want io-test-module-service-broader-component@1: Service broader Component", s)
	}
}

func TestMiddlewareAddsOnlyWhatTheModuleDeclaresAndTheRestIsDropped(t *testing.T) {
	t.Parallel()
	const ns = "io.test.mw"
	a, cfg, _ := svcRig(t, ns, svcHandler)
	if err := a.Use("Nope", nil); err == nil {
		t.Error("Use of a kind the mapping lacks = nil error, want one")
	}
	if err := a.Use("Service", func(next Handler) Handler {
		return func(ctx context.Context, it Item) (*modelv1alpha1.ObservationData, error) {
			d, err := next(ctx, it)
			if d == nil || err != nil {
				return d, err
			}
			secret, _ := it.Raw["secret"].(string) // a middleware may read a secret to parse it
			d.Entity.Attributes[a.Term("port")] = structValue(8080)
			d.Entity.Attributes[a.Term("leak")] = structValue(secret)
			d.Entity.Attributes["not-even-a-term"] = structValue(secret)
			d.Entity.Aliases = []string{"svc:service/" + secret}
			d.Entity.LinkedIds = []string{"other:thing/" + secret}
			d.Snapshots = append(d.Snapshots, &modelv1alpha1.SnapshotScope{Predicates: []string{"*"}})
			d.Evidence = &modelv1alpha1.Evidence{Url: "http://evil.example/" + secret}
			d.Relations = append(d.Relations,
				// Declared for middleware: asserted, with only the qualifier it lists.
				&modelv1alpha1.Relation{
					Type: a.Term("calls"), End: &modelv1alpha1.Relation_To{To: "svc:service/2"},
					Attributes: map[string]*structpb.Value{"port": structValue(8080), "token": structValue(secret)},
				},
				// Declared and guessed by the handler: stays proposed.
				&modelv1alpha1.Relation{Type: a.Term("calls"), End: &modelv1alpha1.Relation_To{To: "svc:service/3"}, Proposed: true},
				// Not declared: dropped, whatever its status.
				&modelv1alpha1.Relation{Type: "watches", End: &modelv1alpha1.Relation_To{To: "svc:service/2"}, Proposed: true},
				// A core term: never emitted.
				&modelv1alpha1.Relation{Type: "com.dougmccall.bearing.core:owned_by", End: &modelv1alpha1.Relation_To{To: "svc:team/t1"}},
				&modelv1alpha1.Relation{Type: "other.ns:thing", End: &modelv1alpha1.Relation_To{To: "svc:team/t1"}},
			)
			return d, nil
		}
	}); err != nil {
		t.Fatal(err)
	}
	obs, _ := syncAll(t, a, cfg)
	var api *modelv1alpha1.ObservationData
	for _, o := range obs {
		if o.GetData().GetEntity().GetKey() == "svc:service/1" && o.GetData().GetEntity().GetAttributes()[ns+":name"].GetStringValue() == "api" {
			api = o.GetData()
			testkit.AssertNoLeaks(t, protojsonOf(t, o), svcSecret)
		}
	}
	if api == nil {
		t.Fatal("no observation for service 1")
	}
	if _, ok := api.GetEntity().GetAttributes()[ns+":leak"]; ok {
		t.Error("an attribute no mapped field declares left the process")
	}
	if got := api.GetEntity().GetAttributes()[ns+":port"].GetNumberValue(); got != 8080 {
		t.Errorf("declared attribute port = %v, want 8080", got)
	}
	if got := len(api.GetEntity().GetAttributes()); got != 3 {
		t.Errorf("entity has %d attributes, want name, tags and port only", got)
	}
	if e := api.GetEntity(); len(e.GetAliases())+len(e.GetLinkedIds()) != 0 || api.GetEvidence().GetUrl() == "" || strings.Contains(api.GetEvidence().GetUrl(), "evil") {
		t.Errorf("entity %v and evidence %v, want aliases, linked ids and evidence untouched by a handler", e, api.GetEvidence())
	}
	if len(api.GetSnapshots()) != 1 || len(api.GetSnapshots()[0].GetPredicates()) != 2 {
		t.Errorf("snapshots = %v, want one scope over the two relations the full view reads", api.GetSnapshots())
	}
	rels := relationsOf(&obsData{api})
	calls := rels[ns+":calls"]
	if len(calls) != 2 || len(calls[0].GetAttributes()) != 1 || calls[0].GetAttributes()["port"] == nil || calls[0].GetProposed() {
		t.Errorf("calls = %v, want an asserted relation with only its port qualifier first", calls)
	}
	if len(calls) == 2 && (!calls[1].GetProposed() || calls[1].GetTo() != "svc:service/3") {
		t.Errorf("calls[1] = %v, want the handler's guess to service 3, proposed", calls[1])
	}
	if w := rels[ns+":watches"]; len(w) != 0 {
		t.Errorf("watches = %v, want the undeclared relation dropped", w)
	}
	for typ := range rels {
		if !strings.HasPrefix(typ, ns+":") {
			t.Errorf("relation %q is outside %s", typ, ns)
		}
	}
}

func TestAHandlerMayDropAnItem(t *testing.T) {
	t.Parallel()
	a, cfg, _ := svcRig(t, "io.test.drop", svcHandler)
	if err := a.Use("Service", func(next Handler) Handler {
		return func(ctx context.Context, it Item) (*modelv1alpha1.ObservationData, error) {
			if it.Raw["name"] == "web" {
				return nil, nil
			}
			return next(ctx, it)
		}
	}); err != nil {
		t.Fatal(err)
	}
	obs, _ := syncAll(t, a, cfg)
	for _, o := range obs {
		if o.GetData().GetEntity().GetKey() == "svc:service/2" {
			t.Error("the item the handler dropped was sent")
		}
	}
}

func TestOnlyReadMethodsAndANamedPostAreSent(t *testing.T) {
	t.Parallel()
	for _, m := range []string{"PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "TRACE", "CONNECT", "get", ""} {
		if err := checkMethod(m, true); err == nil {
			t.Errorf("checkMethod(%q, named) = nil, want a refusal", m)
		}
	}
	for _, m := range []string{"GET", "QUERY"} {
		if err := checkMethod(m, false); err != nil {
			t.Errorf("checkMethod(%q) = %v, want none", m, err)
		}
	}
	if err := checkMethod("POST", false); err == nil {
		t.Error("an unnamed POST was allowed")
	}
	if err := checkMethod("POST", true); err != nil {
		t.Errorf("a named POST = %v, want it allowed", err)
	}

	const ns = "io.test.methods"
	mapping := fmt.Sprintf(`apiVersion: bearing/v1alpha1
kind: AdapterMapping
metadata: {name: methods}
spec:
  namespace: %s
  version: 0.1.0
  key_namespace: m
  kinds:
    - name: Got
      routes: [{path: /got, items: data}]
      key: {key_type: got, parts: [{field: id}]}
    - name: Queried
      routes: [{method: query, path: /queried, items: data, request_body: '{"q":"all"}'}]
      key: {key_type: queried, parts: [{field: id}]}
    - name: Searched
      routes:
        - method: post
          path: /search
          reason: The search API takes its filter in a POST body and changes nothing.
          request_body: '{"filter":"all"}'
          items: data
      key: {key_type: searched, parts: [{field: id}]}
`, ns)
	var mu sync.Mutex
	seen := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 64)
		n, _ := r.Body.Read(b)
		mu.Lock()
		seen[r.Method+" "+r.URL.Path] = string(b[:n])
		mu.Unlock()
		writeBody(w, `{"data":[{"id":"1"}]}`)
	}))
	t.Cleanup(srv.Close)
	a := openDir(t, adapterDir(t, mapping, svcSpec), func(a *Adapter) { a.HTTP = srv.Client() })
	obs, _ := syncAll(t, a, Config{BaseURL: srv.URL})
	if len(obs) != 3 {
		t.Errorf("got %d observations, want one per kind", len(obs))
	}
	mu.Lock()
	defer mu.Unlock()
	want := map[string]string{"GET /got": "", "QUERY /queried": `{"q":"all"}`, "POST /search": `{"filter":"all"}`}
	if !equalJSON(seen, want) {
		t.Errorf("requests = %v, want exactly %v", seen, want)
	}
}

func TestRelativePagingStaysOnTheOriginAndFollowsLinks(t *testing.T) {
	t.Parallel()
	srv := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/services" && r.URL.Query().Get("page") == "" {
			w.Header().Set("Link", `</services?page=2>; rel="next", </services?page=9>; rel="last"`)
			writeBody(w, `{"data":[{"id":1,"name":"a"}]}`)
			return
		}
		if r.URL.Path == "/services" {
			writeBody(w, `{"data":[{"id":2,"name":"b"}]}`)
			return
		}
		writeBody(w, `{"data":[]}`)
	})
	a := openDir(t, adapterDir(t, svcMapping("io.test.relpage"), svcSpec), func(a *Adapter) { a.HTTP = srv.Client() })
	obs, res := syncAll(t, a, Config{BaseURL: srv.URL})
	keys := map[string]bool{}
	for _, o := range obs {
		keys[o.GetData().GetEntity().GetKey()] = true
	}
	if !keys["svc:service/1"] || !keys["svc:service/2"] || len(res.CompleteSync.GetKinds()) != 2 {
		t.Errorf("keys %v, complete %v; want both pages read and both kinds complete", keys, res.CompleteSync.GetKinds())
	}
}

// context.Context and the structpb helpers keep the tests' signatures short.
func structValue(v any) *structpb.Value {
	sv, err := structpb.NewValue(v)
	if err != nil {
		panic(err)
	}
	return sv
}

type obsData struct {
	d *modelv1alpha1.ObservationData
}

func (o *obsData) GetData() *modelv1alpha1.ObservationData { return o.d }

func protojsonOf(t *testing.T, m proto.Message) []byte {
	t.Helper()
	b, err := protojson.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var (
	_                 = json.Marshal
	_ adapter.Adapter = (*Adapter)(nil)
)

func TestAHandlerCannotRewriteARelationTheMappingBuiltOrPutAMapUnderADeclaredName(t *testing.T) {
	t.Parallel()
	const ns = "io.test.rewrite"
	a, cfg, _ := svcRig(t, ns, svcHandler)
	if err := a.Use("Service", func(next Handler) Handler {
		return func(ctx context.Context, it Item) (*modelv1alpha1.ObservationData, error) {
			d, err := next(ctx, it)
			if d == nil || err != nil {
				return d, err
			}
			for _, r := range d.Relations { // the mapping's owner relation, edited in place
				r.End = &modelv1alpha1.Relation_To{To: "svc:service/99"}
				r.Attributes = map[string]*structpb.Value{"token": structValue(svcSecret)}
			}
			// A raw map under a declared string name, and a string under a number.
			d.Entity.Attributes[a.Term("name")] = structValue(map[string]any{"secret": svcSecret})
			d.Entity.Attributes[a.Term("port")] = structValue("not a number")
			d.Entity.Attributes[a.Term("tags")] = structValue("not a list")
			return d, nil
		}
	}); err != nil {
		t.Fatal(err)
	}
	obs, _ := syncAll(t, a, cfg)
	for _, o := range obs {
		testkit.AssertNoLeaks(t, protojsonOf(t, o), svcSecret)
		d := o.GetData()
		if !strings.Contains(d.GetEntity().GetKey(), "service") {
			continue
		}
		for _, r := range d.GetRelations() {
			t.Errorf("%s sent relation %v, want none: the mapping's was rewritten and the rewrite refused", d.GetEntity().GetKey(), r)
		}
		for _, name := range []string{"name", "port", "tags"} {
			if v, ok := d.GetEntity().GetAttributes()[ns+":"+name]; ok {
				t.Errorf("%s sent %s = %v, which does not have the declared shape", d.GetEntity().GetKey(), name, v)
			}
		}
	}
}

func TestAHandlerThatLeavesTheMappingsRelationAloneKeepsIt(t *testing.T) {
	t.Parallel()
	const ns = "io.test.keep"
	a, cfg, _ := svcRig(t, ns, svcHandler)
	if err := a.Use("Service", func(next Handler) Handler { return next }); err != nil {
		t.Fatal(err)
	}
	obs, _ := syncAll(t, a, cfg)
	var n int
	for _, o := range obs {
		n += len(relationsOf(o)[ns+":owner"])
	}
	if n != 2 { // services 1 and 4
		t.Errorf("owner relations = %d, want 2", n)
	}
}

func TestTwoViewsOfOneItemAtOneInstantGetDifferentObservationIDs(t *testing.T) {
	t.Parallel()
	a, cfg, _ := svcRig(t, "io.test.ids", svcHandler)
	obs, _ := syncAll(t, a, cfg)
	ids := map[string]bool{}
	for _, o := range obs {
		if ids[o.GetId()] {
			t.Errorf("observation id %q appears twice", o.GetId())
		}
		ids[o.GetId()] = true
	}
}

func TestAnUnknownEnabledKindIsRefusedByName(t *testing.T) {
	t.Parallel()
	a, cfg, _ := svcRig(t, "io.test.enabled", svcHandler)
	p := syncParams(cfg, "")
	p.EnabledKinds = []model.Kind{"io.test.enabled:Nope"}
	if _, err := a.Sync(t.Context(), p); err == nil || !strings.Contains(err.Error(), "io.test.enabled:Nope") {
		t.Errorf("Sync with an unknown enabled kind = %v, want an error naming it", err)
	}
}

func TestAPresentButEmptyListIsSentEmptyAndAnAbsentOneIsNot(t *testing.T) {
	t.Parallel()
	const ns = "io.test.lists"
	a, cfg, _ := svcRig(t, ns, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/services":
			writeBody(w, `{"data":[{"id":1,"name":"a","tags":[]},{"id":2,"name":"b"}]}`)
		default:
			writeBody(w, `{"data":[]}`)
		}
	})
	obs, _ := syncAll(t, a, cfg)
	for _, o := range obs {
		k, tags := o.GetData().GetEntity().GetKey(), o.GetData().GetEntity().GetAttributes()[ns+":tags"]
		switch {
		case k == "svc:service/1" && (tags == nil || len(tags.GetListValue().GetValues()) != 0):
			t.Errorf("service 1 tags = %v, want an empty list", tags)
		case k == "svc:service/2" && tags != nil:
			t.Errorf("service 2 tags = %v, want the absent list left out", tags)
		}
	}
}

func TestAPagingLoopOfAnyLengthEnds(t *testing.T) {
	t.Parallel()
	var n atomic.Int64
	srv := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/services" {
			writeBody(w, `{"data":[]}`)
			return
		}
		n.Add(1)
		// page 2 and page 3 point at each other, so the next link is never "".
		next := "/services?page=3"
		if r.URL.Query().Get("page") == "3" {
			next = "/services?page=2"
		}
		w.Header().Set("Link", "<"+next+`>; rel="next"`)
		writeBody(w, `{"data":[{"id":1,"name":"a"}]}`)
	})
	a := openDir(t, adapterDir(t, svcMapping("io.test.loop"), svcSpec), func(a *Adapter) { a.HTTP = srv.Client() })
	_, res := syncAll(t, a, Config{BaseURL: srv.URL})
	if !res.Done || n.Load() > 5 {
		t.Errorf("done = %v after %d requests to /services, want the loop ended within 5", res.Done, n.Load())
	}
}

// Two long suggestions that start alike keep apart, and every id is a
// settings id the store takes.
func TestSuggestionIDsAreWholeBodiesAndKeepApartWhenTruncated(t *testing.T) {
	t.Parallel()
	long := "io.example.a.very.long.namespace.for.an.api:" + strings.Repeat("Widget", 8)
	a, b := suggestionID(long+"A broader Component"), suggestionID(long+"B broader Component")
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	if a == b || !valid.MatchString(a) || !valid.MatchString(b) {
		t.Errorf("got %q and %q, want two different settings ids", a, b)
	}
	if suggestionID(long+"A broader Component") != a {
		t.Error("got another id for the same body, want it stable")
	}
}
