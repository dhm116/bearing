package query_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	"bearing.example/internal/duckstore"
	"bearing.example/internal/testkit"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/query"
)

// newServiceQuerier holds a Component, a io.k8s:Service and an com.acme:Api (below
// io.k8s:Service) that each declare Go 1.19, and a Team, under a registry where
// io.k8s:Service extends Component.
func newServiceQuerier(t *testing.T) *query.Querier {
	t.Helper()
	reg, err := model.Core().Extend([]model.KindDef{
		{Name: "io.k8s:Service", Parent: model.KindComponent},
		{Name: "com.acme:Api", Parent: "io.k8s:Service"},
		{Name: "com.acme:Contractor", Parent: model.KindPerson},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return serviceQuerier(t, reg)
}

// serviceQuerier is newServiceQuerier's store with the vocabulary reg.
func serviceQuerier(t *testing.T, reg *model.Registry) *query.Querier {
	t.Helper()
	s, err := duckstore.Open(context.Background(), duckstore.Config{
		Now: func() time.Time { return at(100) }, NewID: testkit.NewSeqIDs("e").NewID, Registry: reg,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	old := attr("runtime", []any{runtimeVal("go", "1.19", "go.mod")})
	obs := []*eventv1alpha1.Observation{
		ob("s1", 1, "Component", "kubernetes:service/acme/job", attr("name", "checkout job"), old),
		ob("s2", 1, "io.k8s:Service", "kubernetes:service/acme/checkout", attr("name", "checkout"), old),
		ob("s3", 1, "com.acme:Api", "kubernetes:service/acme/checkout-api", attr("name", "checkout api"), old),
		ob("s4", 1, "Team", "github:team/acme/checkout", attr("name", "checkout")),
		ob("s5", 1, "Component", "kubernetes:service/acme/owned", rel("owned_by", "github:user/acme/ctr", false)),
		ob("s6", 1, "com.acme:Contractor", "github:user/acme/ctr", attr("name", "ctr")),
	}
	if _, err := s.Ingest(context.Background(), graph.IngestRequest{Source: "k8s", Observations: obs}); err != nil {
		t.Fatal(err)
	}
	return &query.Querier{Graph: s}
}

func TestFindByAKindIncludesItsDescendants(t *testing.T) {
	t.Parallel()
	q := newServiceQuerier(t)
	tests := []struct {
		kind string
		want []string
	}{
		{"Component", []string{"kubernetes:service/acme/checkout", "kubernetes:service/acme/checkout-api", "kubernetes:service/acme/job"}},
		{"io.k8s:Service", []string{"kubernetes:service/acme/checkout", "kubernetes:service/acme/checkout-api"}},
		{"com.acme:Api", []string{"kubernetes:service/acme/checkout-api"}},
	}
	for _, tc := range tests {
		ms, err := q.Find(t.Context(), "checkout", tc.kind, 0)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range ms {
			got = append(got, m.Key)
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("Find in %s got %v, want %v", tc.kind, got, tc.want)
		}
	}
}

func TestRuntimesByAKindIncludeItsDescendants(t *testing.T) {
	t.Parallel()
	q := newServiceQuerier(t)
	got, err := q.Runtimes(t.Context(), query.RuntimesRequest{Language: "go", Below: "1.22", Kind: "Component"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"kubernetes:service/acme/checkout", "kubernetes:service/acme/checkout-api", "kubernetes:service/acme/job"}
	if g := names(got.Below); !slices.Equal(sorted(g), want) {
		t.Errorf("got %v below, want every Component-line record %v", g, want)
	}
}

func TestQueriesRefuseAKindOnlyAConfiguredRegistryKnows(t *testing.T) {
	t.Parallel()
	_, err := serviceQuerier(t, model.Core()).Find(t.Context(), "x", "io.k8s:Service", 0)
	if !errors.Is(err, query.ErrInvalidRequest) {
		t.Fatalf("got %v, want the core registry to refuse io.k8s:Service", err)
	}
}

func sorted(s []string) []string { s = slices.Clone(s); slices.Sort(s); return s }

func TestOwnersTreatsADescendantOfPersonAsAPerson(t *testing.T) {
	t.Parallel()
	q := newServiceQuerier(t)
	o, err := q.Owners(t.Context(), "kubernetes:service/acme/owned", time.Time{}, true)
	if err != nil || len(o.Claims) != 1 {
		t.Fatalf("got %+v, %v, want one owner", o, err)
	}
	if len(o.Teams) != 0 {
		t.Errorf("got teams %+v, want none: an com.acme:Contractor is a Person, not a team", o.Teams)
	}
	core := serviceQuerier(t, model.Core())
	if o, err = core.Owners(t.Context(), "kubernetes:service/acme/owned", time.Time{}, true); err != nil || len(o.Teams) != 1 {
		t.Errorf("got %+v, %v, want the core registry to list it as a team", o, err)
	}
}

func TestAClusterTakesItsDeepestKindForGetAndRuntimes(t *testing.T) {
	t.Parallel()
	q := newServiceQuerier(t)
	job, err := q.Graph.Entity(t.Context(), "kubernetes:service/acme/job") // the older Component
	if err != nil {
		t.Fatal(err)
	}
	svc, err := q.Graph.Entity(t.Context(), "kubernetes:service/acme/checkout")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Graph.Link(t.Context(), []graph.Proposal{{
		A: job.ID, B: svc.ID, Kind: graph.SameAs, Status: graph.Asserted, Rule: "rule/x", Deposit: graph.Deposit{At: at(2), Weight: 1},
	}}); err != nil {
		t.Fatal(err)
	}
	e, err := q.Get(t.Context(), "kubernetes:service/acme/job", time.Time{})
	if err != nil || e.Kind != "io.k8s:Service" {
		t.Fatalf("got kind %q, %v, want io.k8s:Service, not the oldest record's Component", e.Kind, err)
	}
	got, err := q.Runtimes(t.Context(), query.RuntimesRequest{Language: "go", Below: "1.22", Kind: "io.k8s:Service"})
	if err != nil {
		t.Fatal(err)
	}
	if g := sorted(names(got.Below)); !slices.Contains(g, e.Key) {
		t.Errorf("got %v below, want the joined cluster %s among the io.k8s:Service answers", g, e.Key)
	}
}
