package openapi

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/internal/duckstore"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
)

// These tests send the adapter's own observations to a real store, because
// what a snapshot or a complete sync closes is the store's to say. The store
// does not read namespaced predicate names yet (ADR 13, stream A), so the
// relation names are made bare on the way in; kinds keep their full names.

func storeFor(t *testing.T, mod *adapterv1alpha1.VocabularyModule) *duckstore.Store {
	t.Helper()
	var kinds []model.KindDef
	var preds []model.Predicate
	full := func(names []string) (out []model.Kind) {
		for _, n := range names {
			out = append(out, model.Kind(n))
		}
		return out
	}
	for _, term := range mod.GetTerms() {
		switch term.GetType() {
		case modelv1alpha1.TermType_TERM_TYPE_KIND:
			kinds = append(kinds, model.KindDef{Name: model.Kind(mod.GetNamespace() + ":" + term.GetName())})
		case modelv1alpha1.TermType_TERM_TYPE_RELATION:
			preds = append(preds, model.Predicate{
				Name: term.GetName(), Relation: true, Domain: full(term.GetDomain()), Range: full(term.GetRange()),
				Cardinality: term.GetCardinality(), Conflict: term.GetConflict(),
			})
		}
	}
	reg, err := model.Core().Extend(kinds, preds)
	if err != nil {
		t.Fatal(err)
	}
	s, err := duckstore.Open(t.Context(), duckstore.Config{Registry: reg, Now: func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

// bare returns o with its relation and snapshot predicate names without the
// namespace, and no attributes.
func bare(o *eventv1alpha1.Observation, ns string) *eventv1alpha1.Observation {
	o = proto.CloneOf(o)
	o.Data.Entity.Attributes = nil
	for _, r := range o.Data.Relations {
		r.Type = strings.TrimPrefix(r.Type, ns+":")
	}
	for _, sn := range o.Data.Snapshots {
		for i, p := range sn.Predicates {
			sn.Predicates[i] = strings.TrimPrefix(p, ns+":")
		}
	}
	return o
}

func ingest(t *testing.T, s *duckstore.Store, ns string, complete []string, started time.Time, obs ...*eventv1alpha1.Observation) {
	t.Helper()
	req := graph.IngestRequest{Source: "svc", SyncStarted: started}
	for _, o := range obs {
		req.Observations = append(req.Observations, bare(o, ns))
	}
	for _, k := range complete {
		req.Complete = append(req.Complete, model.Kind(k))
	}
	if _, err := s.Ingest(t.Context(), req); err != nil {
		t.Fatalf("Ingest: %v", err)
	}
}

func openFacts(t *testing.T, s *duckstore.Store, pred string) int {
	t.Helper()
	fs, err := s.Facts(t.Context(), graph.FactFilter{Predicate: pred})
	if err != nil {
		t.Fatal(err)
	}
	return len(fs)
}

// clockFrom makes the adapter's clock tick a minute per request.
func clockFrom(a *Adapter, start time.Time) {
	var n atomic.Int64
	a.Now = func() time.Time { return start.Add(time.Duration(n.Add(1)) * time.Minute) }
}

func TestTheMinimalViewDoesNotCloseWhatTheFullViewSaidInTheStore(t *testing.T) {
	t.Parallel()
	const ns = "io.test.snap"
	var ownerless atomic.Bool
	a, cfg, _ := svcRig(t, ns, func(w http.ResponseWriter, r *http.Request) {
		if ownerless.Load() && r.URL.Path == "/services" { // the second sync: service 1 lost its owner
			writeBody(w, `{"data":[{"id":1,"name":"api"},{"id":4,"name":"both","owner":{"id":"t1"}}]}`)
			return
		}
		svcHandler(w, r)
	})
	clockFrom(a, time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	s := storeFor(t, a.Module())
	obs, _ := syncAll(t, a, cfg)
	// Teams, then the full view of the services, then the minimal view of
	// service 1, a minute later.
	for _, o := range obs {
		ingest(t, s, ns, nil, time.Time{}, o)
	}
	// Services 1 and 4 have an owner in the full view; the minimal view has no
	// owner field, so says nothing about it and closes nothing.
	if got := openFacts(t, s, "owner"); got != 2 {
		t.Errorf("open owner facts = %d, want 2: the minimal view must not close the full view's", got)
	}

	// The full view's snapshot does close: a second sync where service 1 has
	// no owner ends that fact and leaves service 4's. If no route sent a
	// snapshot, both would stay open and this would fail.
	ownerless.Store(true)
	obs2, _ := syncAll(t, a, cfg)
	for _, o := range obs2 {
		ingest(t, s, ns, nil, time.Time{}, o)
	}
	if got := openFacts(t, s, "owner"); got != 1 {
		t.Errorf("open owner facts after service 1 lost its owner = %d, want 1", got)
	}
}

// membersMapping: a team's members are listed per team, so Member's route
// takes {team} from the teams read.
func membersMapping(ns string) string {
	return fmt.Sprintf(`apiVersion: bearing/v1alpha1
kind: AdapterMapping
metadata: {name: members}
spec:
  namespace: %s
  version: 0.1.0
  key_namespace: svc
  kinds:
    - name: Team
      routes: [{path: /teams, items: data, paging: {style: link_header}}]
      key: {key_type: team, parts: [{field: id}]}
    - name: Member
      routes:
        - path: /teams/{team}/members
          items: data
          params: [{name: team, from_kind: Team, field: id}]
      key: {key_type: member, parts: [{field: id}]}
      references:
        - {name: belongs_to, field: team, target_kind: Team, style: embedded}
`, ns)
}

const membersSpec = `{"openapi":"3.0.0","components":{"schemas":{}},"paths":{
 "/teams/{team}/members":{"get":{"responses":{"200":{"content":{"application/json":{"schema":{"properties":{"data":{"type":"array","items":{"properties":{
   "id":{},"team":{"properties":{"id":{}}}}}}}}}}}}}}}}`

// membersRig serves two teams on two pages. While broken is set, the first
// page's Link points at another host.
func membersRig(t *testing.T, ns string) (a *Adapter, cfg Config, broken *atomic.Bool, other *svcServer) {
	t.Helper()
	other = newSvc(t, func(w http.ResponseWriter, r *http.Request) { writeBody(w, `{"data":[]}`) })
	broken = &atomic.Bool{}
	srv := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/teams" && r.URL.Query().Get("page") == "2":
			writeBody(w, `{"data":[{"id":"t2"}]}`)
		case r.URL.Path == "/teams":
			next := "/teams?page=2"
			if broken.Load() {
				next = other.URL + "/teams?page=2"
			}
			w.Header().Set("Link", "<"+next+`>; rel="next"`)
			writeBody(w, `{"data":[{"id":"t1"}]}`)
		case strings.HasSuffix(r.URL.Path, "/members"):
			team := strings.Split(r.URL.Path, "/")[2]
			writeBody(w, `{"data":[{"id":"m-`+team+`","team":{"id":"`+team+`"}}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	a = openDir(t, adapterDir(t, membersMapping(ns), membersSpec), func(a *Adapter) { a.HTTP = srv.Client() })
	clockFrom(a, time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	return a, Config{BaseURL: srv.URL, TokenEnv: "TEST_TOKEN"}, broken, other
}

func TestAKindThatTakesParametersFromAStoppedKindIsNotCompleteEither(t *testing.T) {
	t.Parallel()
	const ns = "io.test.stop"
	a, cfg, broken, other := membersRig(t, ns)
	broken.Store(true)
	obs, res := syncAll(t, a, cfg)
	if got := res.CompleteSync.GetKinds(); len(got) != 0 {
		t.Errorf("complete kinds = %v, want none: Team stopped and Member reads per team", got)
	}
	for _, o := range obs {
		if o.GetData().GetEntity().GetKind() == ns+":Member" {
			t.Errorf("a Member was read for teams that were not read in full: %v", o.GetData().GetEntity().GetKey())
		}
	}
	if n := len(other.requests()); n != 0 {
		t.Errorf("the other host got %d requests, want none", n)
	}
}

func TestFactsOfKindsThatWereNotReadStayOpenInTheStore(t *testing.T) {
	t.Parallel()
	const ns = "io.test.keepopen"
	a, cfg, broken, _ := membersRig(t, ns)
	s := storeFor(t, a.Module())

	// A good sync: both teams and both members, complete.
	start1 := time.Date(2026, 11, 28, 11, 0, 0, 0, time.UTC)
	obs, res := syncAll(t, a, cfg)
	ingest(t, s, ns, res.CompleteSync.GetKinds(), start1, obs...)
	if got := openFacts(t, s, "belongs_to"); got != 2 {
		t.Fatalf("after the first sync, open belongs_to facts = %d, want 2", got)
	}

	// A second sync stops Team on page 1's link. It reads no Member, and says
	// neither kind is complete, so nothing it did not read closes. The control
	// below reports what the sync would have claimed without the rule.
	broken.Store(true)
	start2 := time.Date(2026, 11, 28, 13, 0, 0, 0, time.UTC)
	obs2, res2 := syncAll(t, a, cfg)
	ingest(t, s, ns, res2.CompleteSync.GetKinds(), start2, obs2...)
	if got := openFacts(t, s, "belongs_to"); got != 2 {
		t.Errorf("after the stopped sync, open belongs_to facts = %d, want 2: the members were never re-read", got)
	}

	control := storeFor(t, a.Module())
	ingest(t, control, ns, nil, time.Time{}, obs...)
	ingest(t, control, ns, []string{ns + ":Member"}, start2, obs2...)
	if got := openFacts(t, control, "belongs_to"); got == 2 {
		t.Errorf("control: claiming Member complete left %d facts open; the test could not tell the rule from its absence", got)
	}
}
