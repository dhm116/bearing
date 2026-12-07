package query_test

import (
	"context"
	"testing"
	"time"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/internal/duckstore"
	"bearing.example/internal/testkit"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/query"
)

// A relation an adapter sends proposed (a guess) is stored proposed: it
// answers neither "who owns this?" nor "what does this depend on?", and a
// read that asks for proposals sees it (ADR 2).
func TestAProposedRelationIsAbsentFromOwnersAndRelatedAndPresentWithProposed(t *testing.T) {
	t.Parallel()
	s, err := duckstore.Open(context.Background(), duckstore.Config{Now: func() time.Time { return at(100) }, NewID: testkit.NewSeqIDs("e").NewID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	guess := func(typ, to string) func(*modelv1alpha1.ObservationData) {
		return func(d *modelv1alpha1.ObservationData) {
			d.Relations = append(d.Relations, &modelv1alpha1.Relation{Type: typ, End: &modelv1alpha1.Relation_To{To: to}, Proposed: true})
		}
	}
	if _, err := s.Ingest(t.Context(), graph.IngestRequest{Source: "svc", Observations: []*eventv1alpha1.Observation{
		ob("t1", 1, "Team", teamPay, attr("name", "Payments")),
		ob("r1", 1, "Repository", ledger),
		ob("r2", 1, "Repository", payments, guess("owned_by", teamPay), guess("depends_on", ledger)),
	}}); err != nil {
		t.Fatal(err)
	}
	q := &query.Querier{Graph: s, Now: func() time.Time { return at(30) }}
	o, err := q.Owners(t.Context(), payments, time.Time{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Claims) != 0 {
		t.Errorf("owners: got %+v, want no claims", o.Claims)
	}
	for _, dir := range []struct{ ref, direction string }{{payments, "out"}, {ledger, "in"}} {
		r, err := q.Related(t.Context(), dir.ref, "", dir.direction, 1, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Claims) != 0 {
			t.Errorf("related %s %s: got %+v, want no claims", dir.ref, dir.direction, r.Claims)
		}
	}
	e, err := s.Entity(t.Context(), payments)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := s.Facts(t.Context(), graph.FactFilter{Subject: e.ID, WithProposed: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]graph.Status{}
	for _, f := range facts {
		got[f.Predicate] = f.Status
	}
	if got["owned_by"] != graph.Proposed || got["depends_on"] != graph.Proposed {
		t.Errorf("with proposals: got %v, want owned_by and depends_on proposed", got)
	}
}
