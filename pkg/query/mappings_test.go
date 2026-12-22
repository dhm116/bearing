package query_test

import (
	"errors"
	"testing"
	"time"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/internal/duckstore"
	"bearing.example/internal/testkit"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/query"
	"bearing.example/pkg/vocab"
)

// Answers read the mappings in force when they are asked, as they read
// clusters (ADR 13): a Namespace's team_owner answers "who owns it" once
// team_owner is an exact_match of owned_by, and a Namespace is found as an
// Environment once it is broader than one.
func TestAnswersReadTodaysMappings(t *testing.T) {
	t.Parallel()
	ns := model.Kind("io.k8s:Namespace")
	reg, err := model.Core().Extend([]model.KindDef{{Name: ns}}, []model.Predicate{{
		Name: "team_owner", Relation: true, Domain: []model.Kind{ns}, Range: []model.Kind{model.KindTeam},
		Cardinality: modelv1alpha1.Cardinality_CARDINALITY_MANY, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET,
	}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := duckstore.Open(t.Context(), duckstore.Config{Now: func() time.Time { return at(100) }, NewID: testkit.NewSeqIDs("e").NewID, Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.Ingest(t.Context(), graph.IngestRequest{Source: "k8s", Observations: []*eventv1alpha1.Observation{
		ob("o1", 1, string(ns), "k8s:ns/prod", attr("name", "prod"), rel("team_owner", "gh:team/pay", false)),
		ob("o2", 2, "Team", "gh:team/pay", attr("name", "pay")),
	}}); err != nil {
		t.Fatal(err)
	}
	suggest := func(id, sub string, p vocab.MappingPredicate, obj string) vocab.Mapping {
		return vocab.Mapping{ID: id, Version: 1, Subject: sub, Predicate: p, Object: obj, Author: "k8s", Justification: "j", Proposed: true}
	}
	if err := s.PutMappings(t.Context(), []vocab.Mapping{
		suggest("owner", "team_owner", vocab.ExactMatch, "owned_by"), suggest("ns-env", string(ns), vocab.Broader, "Environment"),
	}, at(3)); err != nil {
		t.Fatal(err)
	}
	q := &query.Querier{Graph: s}
	answers := func() (owners, envs int) {
		t.Helper()
		o, err := q.Owners(t.Context(), "k8s:ns/prod", time.Time{}, false)
		if err != nil {
			t.Fatal(err)
		}
		ms, err := q.Find(t.Context(), "prod", "Environment", 0)
		if err != nil {
			t.Fatal(err)
		}
		return len(o.Claims), len(ms)
	}
	if o, e := answers(); o != 0 || e != 0 {
		t.Fatalf("got %d owners and %d environments before any decision, want none", o, e)
	}
	for i, id := range []string{"owner", "ns-env"} {
		if err := s.DecideMapping(t.Context(), graph.MappingDecision{ID: "d" + id, Kind: graph.MappingAccept, MappingID: id, Version: 1, Actor: "p", At: at(10 + i)}); err != nil {
			t.Fatal(err)
		}
	}
	if o, e := answers(); o != 1 || e != 1 {
		t.Errorf("got %d owners and %d environments after the mappings, want 1 and 1", o, e)
	}
	// A past answer reads today's mappings too.
	if o, err := q.Owners(t.Context(), "k8s:ns/prod", at(2), false); err != nil || len(o.Claims) != 1 {
		t.Errorf("got %+v, %v as of before the decision, want the owner: answers read today's mappings", o, err)
	}
}

func TestMappingsListsWhatIsOpenAndRefusesAnUnknownStatus(t *testing.T) {
	t.Parallel()
	s, err := duckstore.Open(t.Context(), duckstore.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.PutMappings(t.Context(), []vocab.Mapping{{
		ID: "team-label", Version: 1, Subject: "Component", Predicate: vocab.Derives, Object: "owned_by",
		Rule: &vocab.Rule{TargetKind: "Team", Key: "{{ .team }}"}, Author: "k8s", Justification: "j", Proposed: true,
	}}, at(1)); err != nil {
		t.Fatal(err)
	}
	q := &query.Querier{Graph: s}
	ms, err := q.Mappings(t.Context(), "proposed", 0)
	if err != nil || len(ms) != 1 || ms[0].Rule == nil || ms[0].Rule.Key != "{{ .team }}" || ms[0].Status != "proposed" {
		t.Fatalf("got %+v, %v, want the proposed rule with its body", ms, err)
	}
	if _, err := q.Mappings(t.Context(), "bogus", 0); !errors.Is(err, query.ErrInvalidRequest) {
		t.Errorf("got %v, want ErrInvalidRequest", err)
	}
}
