package openapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"bearing.example/adapters/openapi/spec"
	configv1alpha1 "bearing.example/gen/go/bearing/config/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/adapter"
)

func kindP(name, path, routeExtra, keyY, extra string) string {
	if keyY == "" {
		keyY = "      key: {key_type: thing, parts: [{field: id}]}\n"
	}
	return "    - name: " + name + "\n      routes:\n        - path: " + path + "\n" + routeExtra + keyY + extra
}

func kindY(name, routeExtra, keyY, extra string) string {
	return kindP(name, "/"+strings.ToLower(name), routeExtra, keyY, extra)
}

func mapY(kinds ...string) string { return loadHead + "  kinds:\n" + strings.Join(kinds, "") }

func TestCompileRefusesEachMistakeInAMappingNamingIt(t *testing.T) {
	t.Parallel()
	fieldsOf := func(lines ...string) string {
		return "      fields:\n        - " + strings.Join(lines, "\n        - ") + "\n"
	}
	refsOf := func(lines ...string) string {
		return "      references:\n        - " + strings.Join(lines, "\n        - ") + "\n"
	}
	for _, c := range []struct{ name, yaml, want string }{
		{"a wrong apiVersion", strings.Replace(mapY(kindY("A", "", "", "")), "apiVersion: bearing/v1alpha1", "apiVersion: x", 1), "want apiVersion"},
		{"no version", strings.Replace(mapY(kindY("A", "", "", "")), "  version: 0.1.0\n", "  version:\n", 1), "spec.version is required"},
		{"a bad key namespace", strings.Replace(mapY(kindY("A", "", "", "")), "key_namespace: t", "key_namespace: T", 1), "key_namespace"},
		{"no kinds", loadHead, "spec.kinds is empty"},
		{"a kind twice", mapY(kindY("A", "", "", ""), kindY("A", "", "", "")), "listed twice"},
		{"a suggestion with no predicate", mapY(kindY("A", "", "", "")) + "  suggestions:\n    - {term: A, object: Component}\n", "needs a predicate"},
		{"no routes", mapY("    - name: A\n      key: {key_type: thing, parts: [{field: id}]}\n"), "routes is empty"},
		{"a reason on a GET", mapY(kindY("A", "          reason: because\n", "", "")), "belongs on a POST"},
		{"a body on a GET", mapY(kindY("A", "          request_body: x\n", "", "")), "no request_body"},
		{"a bad items path", mapY(kindY("A", "          items: a..b\n", "", "")), "empty segment"},
		{"a bad parameter name", mapY(kindP("A", "/a/{Bad}", "", "", "")), "must be lowercase"},
		{"a param not in the path", mapY(kindY("A", "          params: [{name: x, value: v}]\n", "", "")), "not in the path"},
		{"a param with no source", mapY(kindP("A", "/a/{x}", "          params: [{name: x}]\n", "", "")), "exactly one of"},
		{"a bad config key", mapY(kindP("A", "/a/{x}", "          params: [{name: x, config: Bad}]\n", "", "")), "config key"},
		{"from_kind not before", mapY(kindP("A", "/a/{x}", "          params: [{name: x, from_kind: A, field: id}]\n", "", "")), "listed before"},
		{"from_kind with a list field", mapY(kindY("B", "", "", ""), kindP("A", "/a/{x}", "          params: [{name: x, from_kind: B, field: 'ids[]'}]\n", "", "")), "no []"},
		{"two kinds of parameter lists", mapY(kindY("B", "", "", ""), kindP("A", "/a/{x}/{y}", "          params: [{name: x, from_kind: B, field: id}, {name: y, from_kind: B, field: id}]\n", "", "")), "one kind only"},
		{"token paging with no next", mapY(kindY("A", "          paging: {style: token, param: p}\n", "", "")), "paging.next"},
		{"token paging with no param", mapY(kindY("A", "          paging: {style: token, next: n}\n", "", "")), "paging.param"},
		{"a page size with no parameter", mapY(kindY("A", "          paging: {size: 5}\n", "", "")), "size_param"},
		{"a bad size parameter", mapY(kindY("A", "          paging: {size_param: '1x'}\n", "", "")), "size_param"},
		{"a bad key type", mapY(kindY("A", "", "      key: {key_type: Bad, parts: [{field: id}]}\n", "")), "key_type"},
		{"no key parts", mapY(kindY("A", "", "      key: {key_type: thing}\n", "")), "key.parts is empty"},
		{"a list in a key part", mapY(kindY("A", "", "      key: {key_type: thing, parts: [{field: 'a[]'}]}\n", "")), "no []"},
		{"a bad field path", mapY(kindY("A", "", "", fieldsOf("path: a..b"))), "empty segment"},
		{"a field with no path or name", mapY(kindY("A", "", "", fieldsOf("type: string"))), "needs a name"},
		{"a bad field name", mapY(kindY("A", "", "", fieldsOf("{path: a, name: Bad}"))), "lowercase"},
		{"a list read as one value", mapY(kindY("A", "", "", fieldsOf("{path: 'a[]', name: x, cardinality: one}"))), "cardinality is many"},
		{"one name with two shapes", mapY(kindY("A", "", "", fieldsOf("{path: a, name: x}")), kindY("B", "", "", fieldsOf("{path: a, name: x, type: float}"))), "one shape"},
		{"a bad reference name", mapY(kindY("A", "", "", refsOf("{name: Bad, field: x, target_kind: A}"))), "lowercase"},
		{"a bad qualifier", mapY(kindY("A", "", "", refsOf("{name: r, field: x, target_kind: A, qualifiers: [Bad]}"))), "qualifier"},
		{"a list reference", mapY(kindY("A", "", "", refsOf("{name: r, field: 'x[]', target_kind: A}"))), "no []"},
		{"a relation twice", mapY(kindY("A", "", "", refsOf("{name: r, field: x, target_kind: A}", "{name: r, field: y, target_kind: A}"))), "listed twice"},
		{"a relation with two shapes", mapY(kindY("A", "", "", refsOf("{name: r, field: x, target_kind: A, cardinality: one}")), kindY("B", "", "", refsOf("{name: r, field: x, target_kind: A}"))), "one shape"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pb, err := ParseMapping("m.yaml", []byte(c.yaml))
			if err != nil {
				t.Fatalf("ParseMapping: %v", err)
			}
			if _, err := compile("m.yaml", pb); err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "m.yaml: ") {
				t.Errorf("compile error = %v, want one naming m.yaml and containing %q", err, c.want)
			}
		})
	}
}

func TestAFieldWithNoNameIsNamedFromItsPath(t *testing.T) {
	t.Parallel()
	pb, err := ParseMapping("m.yaml", []byte(mapY(kindY("A", "", "", "      fields:\n        - path: Spec.a-b.c\n"))))
	if err != nil {
		t.Fatal(err)
	}
	m, err := compile("m.yaml", pb)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.kinds[0].fields[0].name; got != "spec_a_b_c" {
		t.Errorf("default name = %q, want spec_a_b_c", got)
	}
}

func TestParseMappingRefusesWrongShapesOfValues(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, yaml, want string }{
		{"a scalar for a message", strings.Replace(loadHead, "  namespace: io.test.load\n", "", 1)[:0] + "apiVersion: bearing/v1alpha1\nkind: AdapterMapping\nspec: x\n", "wants a mapping of fields"},
		{"a scalar for a map", strings.Replace(loadHead, "  name: t\n", "  name: t\n  labels: x\n", 1) + loadKind, "mapping of keys"},
		{"a map key set twice", strings.Replace(loadHead, "  name: t\n", "  name: t\n  labels: {a: b, a: c}\n", 1) + loadKind, "set twice"},
		{"a list as a map value", strings.Replace(loadHead, "  name: t\n", "  name: t\n  labels: {a: [1]}\n", 1) + loadKind, "single value"},
		{"a number for an enum", loadHead + strings.Replace(loadKind, "- path: /things", "- method: 5\n          path: /things", 1), "wants a name"},
		{"a long unknown enum value", loadHead + strings.Replace(loadKind, "- path: /things", "- method: "+strings.Repeat("x", 100)+"\n          path: /things", 1), "..."},
		{"a structured map key", strings.Replace(loadHead, "  name: t\n", "  name: t\n  labels: {[a]: b}\n", 1) + loadKind, "plain text"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseMapping("m.yaml", []byte(c.yaml)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("ParseMapping error = %v, want one containing %q", err, c.want)
			}
		})
	}
	// An empty value is an unset field, which compile then refuses by name.
	pb, err := ParseMapping("m.yaml", []byte(strings.Replace(mapY(kindY("A", "", "", "")), "  version: 0.1.0\n", "  version:\n", 1)))
	if err != nil || pb.GetSpec().GetVersion() != "" {
		t.Errorf("an empty version = %q, %v; want it unset", pb.GetSpec().GetVersion(), err)
	}
	m, err := ParseMapping("m.yaml", []byte(strings.Replace(loadHead, "  name: t\n", "  name: t\n  labels: {a: b, c: d}\n", 1)+loadKind))
	if err != nil || len(m.GetMetadata().GetLabels()) != 2 {
		t.Errorf("labels = %v, %v; want the map read", m.GetMetadata().GetLabels(), err)
	}
}

func TestNewAndOpenNameThePathOfWhatIsWrong(t *testing.T) {
	t.Parallel()
	good := adapterDir(t, mapY(kindY("A", "", "", "")), "{}")
	f, err := spec.ReadDir(good)
	if err != nil {
		t.Fatal(err)
	}
	// Embedded files have no directory, so errors name the file alone.
	badLock := f
	badLock.Dir, badLock.Lock = "", []byte("nope: 1\n")
	if _, err := New(badLock); err == nil || !strings.Contains(err.Error(), "spec.lock") {
		t.Errorf("New with a bad lock = %v, want one naming spec.lock", err)
	}
	notJSON := adapterDir(t, mapY(kindY("A", "", "", "")), "[1]")
	if _, err := Open(notJSON); err == nil || !strings.Contains(err.Error(), "spec.json") || !strings.Contains(err.Error(), notJSON) {
		t.Errorf("Open with a spec that is not an object = %v, want one naming %s", err, notJSON)
	}
	g, err := spec.ReadDir(notJSON)
	if err != nil {
		t.Fatal(err)
	}
	g.Dir = ""
	if _, err := New(g); err == nil || !strings.Contains(err.Error(), "spec.json: ") {
		t.Errorf("New(embedded) with a spec that is not an object = %v, want spec.json named alone", err)
	}
}

func TestHandleIsNotSupported(t *testing.T) {
	t.Parallel()
	a := openDir(t, adapterDir(t, mapY(kindY("A", "", "", "")), "{}"), nil)
	if _, err := a.Handle(t.Context(), adapter.HandleParams{}); !errors.Is(err, adapter.ErrNotSupported) {
		t.Errorf("Handle = %v, want ErrNotSupported", err)
	}
}

// api serves paths from a map of path to body, and anything else 404.
func api(t *testing.T, bodies map[string]string) *svcServer {
	t.Helper()
	return newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if b, ok := bodies[r.URL.Path]; ok {
			writeBody(w, b)
			return
		}
		http.NotFound(w, r)
	})
}

func rigOf(t *testing.T, mapping string, srv *svcServer) (*Adapter, Config) {
	t.Helper()
	a := openDir(t, adapterDir(t, mapping, svcSpec), func(a *Adapter) { a.HTTP = srv.Client() })
	return a, Config{BaseURL: srv.URL}
}

func syncErr(t *testing.T, a *Adapter, p adapter.SyncParams) error {
	t.Helper()
	_, err := a.Sync(t.Context(), p)
	if err == nil {
		t.Fatal("Sync = nil error, want one")
	}
	return err
}

func TestSyncRefusesAConfigThatCouldSendCredentialsSomewhereWrong(t *testing.T) {
	t.Parallel()
	a := openDir(t, adapterDir(t, mapY(kindY("A", "", "", "")), "{}"), nil)
	for name, cfg := range map[string]string{ //nolint:gosec // G101: names of cases, not credentials
		"not JSON":         `{`,
		"an unknown field": `{"base_url":"https://x.test","nope":1}`,
		"no base URL":      `{}`,
		"plain http":       `{"base_url":"http://example.com"}`,
		"a query":          `{"base_url":"https://x.test/?q=1"}`,
		"a reserved token": `{"base_url":"https://x.test","token_env":"BEARING_STORE_PASSWORD"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := syncErr(t, a, adapter.SyncParams{Config: []byte(cfg)})
			var ae *adapter.Error
			if !errors.As(err, &ae) || ae.Code != adapter.CodeInvalidParams {
				t.Errorf("Sync error = %v, want an invalid-params error", err)
			}
		})
	}
}

func TestSyncRefusesACursorItDidNotMake(t *testing.T) {
	t.Parallel()
	srv := api(t, nil)
	a, cfg := rigOf(t, mapY(kindY("A", "", "", "")), srv)
	for name, cur := range map[string]string{
		"not JSON": "{", "a negative position": `{"k":-1}`, "too long": strings.Repeat("a", maxCursorBytes+1),
	} {
		if err := syncErr(t, a, syncParams(cfg, cur)); !strings.Contains(err.Error(), "bad cursor") {
			t.Errorf("%s: Sync error = %v, want bad cursor", name, err)
		}
	}
}

func TestParametersFromConfigAndConstantsFillThePath(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var paths []string
	srv := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		writeBody(w, `{"data":[{"id":"1"}]}`)
	})
	m := mapY(kindP("A", "/orgs/{org}/v/{ver}", "          items: data\n          params: [{name: org, config: org}, {name: ver, value: v1}]\n", "", ""))
	a, cfg := rigOf(t, m, srv)
	if err := syncErr(t, a, syncParams(cfg, "")); !strings.Contains(err.Error(), "params.org is required") {
		t.Errorf("Sync without the config param = %v, want it named", err)
	}
	cfg.Params = map[string]string{"org": "ac me"}
	if obs, _ := syncAll(t, a, cfg); len(obs) != 1 {
		t.Errorf("observations = %d, want 1", len(obs))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 || paths[0] != "/orgs/ac me/v/v1" {
		t.Errorf("paths = %q, want the config value escaped into the route", paths)
	}
}

func TestAValueFromTheSourceThatIsNotAPathSegmentStopsTheSync(t *testing.T) {
	t.Parallel()
	srv := api(t, map[string]string{"/teams": `{"data":[{"id":".."}]}`})
	a := openDir(t, adapterDir(t, membersMapping("io.test.dots"), membersSpec), func(a *Adapter) { a.HTTP = srv.Client() })
	cfg := Config{BaseURL: srv.URL}
	if err := syncErr(t, a, syncParams(cfg, `{"k":1,"v":{"Team/id":[".."]}}`)); !strings.Contains(err.Error(), "path segment") {
		t.Errorf("Sync = %v, want the value refused", err)
	}
	if err := syncErr(t, openDir(t, adapterDir(t, mapY(kindP("A", "/a/%zz", "", "", "")), "{}"), nil), syncParams(Config{BaseURL: "https://x.test"}, "")); !strings.Contains(err.Error(), "route") {
		t.Errorf("Sync with an unparsable route = %v", err)
	}
}

func TestSyncSaysWhatWasWrongWithAResponse(t *testing.T) {
	t.Parallel()
	srv := api(t, map[string]string{"/notjson": `<html>`, "/nolist": `{"other":1}`, "/bare": `[{"id":"1"},"skip me",{"id":"2"}]`})
	for _, c := range []struct{ path, items, want string }{
		{"/notjson", "items: data", "not JSON"},
		{"/nolist", "items: data", "no list of items"},
	} {
		a, cfg := rigOf(t, mapY(kindP("A", c.path, "          "+c.items+"\n", "", "")), srv)
		if err := syncErr(t, a, syncParams(cfg, "")); !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Sync = %v, want %q", c.path, err, c.want)
		}
	}
	a, cfg := rigOf(t, mapY(kindP("A", "/bare", "", "", "")), srv)
	if obs, _ := syncAll(t, a, cfg); len(obs) != 2 {
		t.Errorf("a response that is the list itself gave %d observations, want 2 (the non-object is skipped)", len(obs))
	}
}

func TestSyncReportsUpstreamFailuresWithoutTheQueryOrTheBody(t *testing.T) {
	t.Parallel()
	srv := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/denied":
			http.Error(w, "secret-body-text", http.StatusUnauthorized)
		case "/broken":
			http.Error(w, "secret-body-text", http.StatusInternalServerError)
		case "/big":
			writeBody(w, `{"data":[{"id":"1","pad":"`+strings.Repeat("x", 200)+`"}]}`)
		case "/short":
			w.Header().Set("Content-Length", "500")
			_, _ = w.Write([]byte(`{"data":`))
		case "/loop":
			http.Redirect(w, r, "/loop?again=1&token=q-secret", http.StatusFound)
		}
	})
	for _, c := range []struct{ path, want string }{
		{"/denied", "status 401 (check the token"},
		{"/broken", "status 500"},
		{"/big", "larger than 100 bytes"},
		{"/short", "read response"},
		{"/loop", "10 redirects"},
	} {
		a, cfg := rigOf(t, mapY(kindP("A", c.path, "          items: data\n", "", "")), srv)
		a.maxBody = 100
		err := syncErr(t, a, syncParams(cfg, ""))
		var ae *adapter.Error
		if !errors.As(err, &ae) || ae.Code != adapter.CodeUpstream || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Sync = %v, want an upstream error containing %q", c.path, err, c.want)
		}
		for _, leak := range []string{"secret-body-text", "q-secret", "again=1"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: error %q holds %q", c.path, err, leak)
			}
		}
	}
	// A server that is gone.
	gone := httptest.NewServer(http.NotFoundHandler())
	url, client := gone.URL, gone.Client()
	gone.Close()
	a := openDir(t, adapterDir(t, mapY(kindP("A", "/x", "          paging: {size: 5, size_param: per_page}\n", "", "")), "{}"), func(a *Adapter) { a.HTTP = client })
	err := syncErr(t, a, syncParams(Config{BaseURL: url}, ""))
	if !strings.Contains(err.Error(), "request: ") || !strings.Contains(err.Error(), url+"/x") || strings.Contains(err.Error(), "per_page") {
		t.Errorf("Sync to a closed server = %v, want the transport error with the URL but not its query", err)
	}
}

func TestAHandlerErrorFailsTheSyncNamingTheKind(t *testing.T) {
	t.Parallel()
	a, cfg, _ := svcRig(t, "io.test.herr", svcHandler)
	if err := a.Use("Team", func(Handler) Handler {
		return func(context.Context, Item) (*modelv1alpha1.ObservationData, error) { return nil, errors.New("boom") }
	}); err != nil {
		t.Fatal(err)
	}
	err := syncErr(t, a, syncParams(cfg, ""))
	var ae *adapter.Error
	if !errors.As(err, &ae) || ae.Code != adapter.CodeInternal || !strings.Contains(err.Error(), "Team: boom") {
		t.Errorf("Sync = %v, want an internal error naming Team", err)
	}
}

func TestACursorOrLinkThatIsNotAURLStopsTheKind(t *testing.T) {
	t.Parallel()
	const ns = "io.test.badurl"
	srv := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<http://%zz>; rel="next"`)
		writeBody(w, `{"data":[]}`)
	})
	a := openDir(t, adapterDir(t, svcMapping(ns), svcSpec), func(a *Adapter) { a.HTTP = srv.Client() })
	cfg := Config{BaseURL: srv.URL}
	_, res := syncAll(t, a, cfg)
	if len(res.CompleteSync.GetKinds()) != 1 { // Team has no paging; Service stopped
		t.Errorf("complete kinds = %v, want only Team", res.CompleteSync.GetKinds())
	}
	r, err := a.Sync(t.Context(), syncParams(cfg, `{"k":1,"n":"http://%zz"}`))
	if err != nil || !r.Done || len(r.CompleteSync.GetKinds()) != 1 {
		t.Errorf("Sync with a cursor that is not a URL = %v, %v; want the Service kind stopped", r, err)
	}
}

func TestEnabledKindsLimitWhatIsEmittedButNotWhatSuppliesParameters(t *testing.T) {
	t.Parallel()
	const ns = "io.test.filter"
	a, cfg, _, _ := membersRig(t, ns)
	obs, res := syncAll(t, a, cfg, ns+":Member")
	for _, o := range obs {
		if o.GetData().GetEntity().GetKind() != ns+":Member" {
			t.Errorf("emitted %s, want only the enabled Member", o.GetData().GetEntity().GetKind())
		}
	}
	if len(obs) != 2 || len(res.CompleteSync.GetKinds()) != 1 || res.CompleteSync.GetKinds()[0] != ns+":Member" {
		t.Errorf("observations %d, complete %v; want both members, and only Member complete", len(obs), res.CompleteSync.GetKinds())
	}
}

func TestItemsWithNoUsableKeyAreSkippedAndOddValuesAreHandled(t *testing.T) {
	t.Parallel()
	const ns = "io.test.odd"
	m := fmt.Sprintf(`apiVersion: bearing/v1alpha1
kind: AdapterMapping
metadata: {name: odd}
spec:
  namespace: %s
  version: 0.1.0
  key_namespace: k
  kinds:
    - name: Thing
      routes: [{path: /things, items: data}]
      key: {key_type: thing, parts: [{value: fixed}, {field: id}]}
      fields:
        - {path: up, name: up, type: bool}
        - {path: at, name: at, type: time}
        - {path: any, name: any, type: json}
        - {path: nested, name: nested}
        - {path: gone, name: gone}
      references:
        - {name: owner, field: owner, target_kind: Thing}
`, ns)
	srv := api(t, map[string]string{"/things": `{"data":[
	  {"id":"ok","up":true,"at":"2026-01-02T03:04:05Z","any":"scalar","nested":null,"gone":null,"owner":"not an object","extra":null},
	  {"id":1.5},{"id":"a/b"},{"other":1},{"id":""},
	  {"id":"bad","up":"yes","at":"yesterday"}]}`})
	a, cfg := rigOf(t, m, srv)
	obs, _ := syncAll(t, a, cfg)
	var ok, bad int
	for _, o := range obs {
		switch o.GetData().GetEntity().GetKey() {
		case "k:thing/fixed/ok":
			ok++
			at := attrs(o)
			if at[ns+":up"] != true || at[ns+":any"] != "scalar" || at[ns+":at"] != "2026-01-02T03:04:05.000000Z" || len(o.GetData().GetRelations()) != 0 {
				t.Errorf("the good item = %v, want bool, json scalar and time read, no relation", at)
			}
		case "k:thing/fixed/bad":
			bad++
			if len(attrs(o)) != 0 {
				t.Errorf("the item with the wrong types sent %v, want none", attrs(o))
			}
		default:
			t.Errorf("an item with no usable key was sent: %s", o.GetData().GetEntity().GetKey())
		}
	}
	if ok != 1 || bad != 1 {
		t.Errorf("good %d, wrong-typed %d; want one each", ok, bad)
	}
}

func TestAFieldThatIsPresentButNullIsNotRead(t *testing.T) {
	t.Parallel()
	vals, lists := fieldPathOf(t, "a.b").getn(map[string]any{"a": map[string]any{"b": nil}})
	if len(vals) != 0 || lists != 0 {
		t.Errorf("getn = %v, %d; want nothing", vals, lists)
	}
}

func fieldPathOf(t *testing.T, s string) fieldPath {
	t.Helper()
	p, err := parsePath(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRefusedRequestsAreViolationsAndNeverReachTheNetwork(t *testing.T) {
	t.Parallel()
	srv := api(t, nil)
	f := newFetcher(mustURL(t, srv.URL), srv.Client(), "tok", func() time.Time { return time.Time{} })
	_, err := f.get(t.Context(), &route{method: "DELETE", pb: &configv1alpha1.Route{}}, mustURL(t, srv.URL+"/x"))
	if !errors.Is(err, ErrViolation) || len(srv.requests()) != 0 {
		t.Errorf("a DELETE = %v after %d requests, want a violation and none sent", err, len(srv.requests()))
	}
	if !strings.Contains(err.Error(), "method") {
		t.Errorf("error %q does not give the reason", err)
	}
	u, _ := url.Parse("http://u:p@elsewhere.test/a?b=c")
	if err := f.checkURL(u); err == nil || strings.Contains(err.Error(), "p@") || strings.Contains(err.Error(), "b=c") {
		t.Errorf("checkURL = %v, want a violation without userinfo or query", err)
	}
}

func TestSchemaPathsFollowRefsAndStopAtLoopsAndSwagger2Shapes(t *testing.T) {
	t.Parallel()
	doc, err := parseSpec([]byte(`{
	  "paths": {"/a": {"get": {"responses": {"200": {"schema": {"$ref": "#/definitions/List"}}}}},
	           "/b": {"get": {"responses": {"200": {"schema": {"$ref": "http://elsewhere/x.json"}}}}}},
	  "definitions": {
	    "List": {"properties": {"items": {"type": "array", "items": {"$ref": "#/definitions/Node"}}}},
	    "Node": {"allOf": [{"properties": {"name": {}}}, {"properties": {"child": {"$ref": "#/definitions/Node"}}}],
	             "properties": {"tags": {"additionalProperties": {"type": "string"}}}}
	  }}`))
	if err != nil {
		t.Fatal(err)
	}
	got := doc.pathsFor(&route{path: "/a", method: "GET", items: fieldPathOf(t, "items"), pb: &configv1alpha1.Route{}})
	for _, want := range []string{"name", "child", "tags", "tags.*"} {
		if !got[want] {
			t.Errorf("paths = %v, want %q described", got, want)
		}
	}
	if got["child.child"] {
		t.Error("a schema that contains itself was followed into its own loop")
	}
	if got.Label([]string{"tags", "any-key"}) != "tags.*" || got.Label([]string{"nope"}) != "other" {
		t.Errorf("labels = %q and %q, want tags.* and other", got.Label([]string{"tags", "any-key"}), got.Label([]string{"nope"}))
	}
	if n := len(doc.pathsFor(&route{path: "/b", method: "GET", pb: &configv1alpha1.Route{}})); n != 0 {
		t.Errorf("a ref outside the document described %d paths, want none", n)
	}
	view := doc.pathsFor(&route{pb: &configv1alpha1.Route{View: "Node"}})
	if !view["name"] {
		t.Errorf("a view found under definitions described %v, want name", view)
	}
	if _, err := parseSpec([]byte(`[1]`)); err == nil {
		t.Error("parseSpec accepted a spec that is not an object")
	}
}

func TestAnEmbeddedReferenceFieldThatIsAListMakesNoRelation(t *testing.T) {
	t.Parallel()
	const ns = "io.test.reflist"
	a, cfg, _ := svcRig(t, ns, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/services" {
			writeBody(w, `{"data":[{"id":1,"owner":[{"id":"t1"},{"id":"t1"}]}]}`)
			return
		}
		writeBody(w, `{"data":[]}`)
	})
	obs, _ := syncAll(t, a, cfg)
	for _, o := range obs {
		if n := len(o.GetData().GetRelations()); n != 0 {
			t.Errorf("%s sent %d relations from a list under owner, want none: a reference names one object", o.GetData().GetEntity().GetKey(), n)
		}
	}
}
