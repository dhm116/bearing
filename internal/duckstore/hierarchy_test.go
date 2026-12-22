package duckstore

import (
	"errors"
	"slices"
	"testing"
	"time"

	"bearing.example/internal/testkit"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/vocab"
)

// hierarchyStore is a store whose vocabulary has io.k8s:Service and
// io.systemd:Unit under com.acme:Workload, a Component with no identity, and
// com.acme:Api under io.k8s:Service.
func hierarchyStore(t *testing.T) *Store {
	t.Helper()
	reg, err := model.Core().Extend([]model.KindDef{
		{Name: "com.acme:Workload", Parent: model.KindComponent},
		{Name: "io.k8s:Service", Parent: "com.acme:Workload"},
		{Name: "io.systemd:Unit", Parent: "com.acme:Workload"},
		{Name: "com.acme:Api", Parent: "io.k8s:Service"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return newStore(t, Config{Now: func() time.Time { return at(1000) }, NewID: testkit.NewSeqIDs("id-").NewID, Registry: reg})
}

// idOf is the record a key names.
func idOf(t *testing.T, s *Store, key string) string {
	t.Helper()
	return string(clusterOf(t, s, key))
}

func TestLinkNeverBridgesTwoKindsKeptApartThroughAThird(t *testing.T) {
	t.Parallel()
	s := hierarchyStore(t)
	ingestOK(t, s, "src",
		obs("o1", 0, "Component", "c:a/1"),
		obs("o2", 1, "io.k8s:Service", "k:a/1"),
		obs("o3", 2, "io.systemd:Unit", "u:a/1"),
		obs("o4", 3, "com.acme:Api", "a:a/1"))
	c, k, u, a := idOf(t, s, "c:a/1"), idOf(t, s, "k:a/1"), idOf(t, s, "u:a/1"), idOf(t, s, "a:a/1")

	link(t, s, sameAs(c, k, graph.Asserted, "r"))
	wantClusters(t, s, map[string]graph.EntityID{"c:a/1": graph.EntityID(c), "k:a/1": graph.EntityID(c)})

	// The Component record alone may join the io.systemd:Unit; its cluster,
	// which holds an io.k8s:Service, may not.
	link(t, s, sameAs(c, u, graph.Asserted, "r"), sameAs(k, a, graph.Asserted, "r"))
	wantClusters(t, s, map[string]graph.EntityID{
		"c:a/1": graph.EntityID(c), "k:a/1": graph.EntityID(c), "a:a/1": graph.EntityID(c), "u:a/1": graph.EntityID(u),
	})
}

func TestDecideJoinRefusesAClusterHoldingAKindKeptApart(t *testing.T) {
	t.Parallel()
	s := hierarchyStore(t)
	ingestOK(t, s, "src",
		obs("o1", 0, "Component", "c:a/1"),
		obs("o2", 1, "io.k8s:Service", "k:a/1"),
		obs("o3", 2, "io.systemd:Unit", "u:a/1"))
	c, k, u := idOf(t, s, "c:a/1"), idOf(t, s, "k:a/1"), idOf(t, s, "u:a/1")

	decide(t, s, graph.Decision{ID: "e1", Kind: graph.Join, A: c, B: k})
	_, err := s.Decide(t.Context(), graph.Decision{ID: "e2", Kind: graph.Join, A: c, B: u, Actor: "local:501"})
	if !errors.Is(err, graph.ErrInvalidDecision) {
		t.Fatalf("got %v, want ErrInvalidDecision for a io.systemd:Unit joining a io.k8s:Service cluster", err)
	}
	wantClusters(t, s, map[string]graph.EntityID{"c:a/1": graph.EntityID(c), "k:a/1": graph.EntityID(c), "u:a/1": graph.EntityID(u)})
}

func TestRecordsAndFindOfAKindIncludeItsDescendants(t *testing.T) {
	t.Parallel()
	s := hierarchyStore(t)
	ingestOK(t, s, "src",
		obs1("c", 0, "Component", "c:svc/checkout"),
		obs1("k", 1, "io.k8s:Service", "k:svc/checkout-k8s"),
		obs1("a", 2, "com.acme:Api", "a:svc/checkout-api"),
		obs1("u", 3, "io.systemd:Unit", "u:svc/checkout-unit"),
		obs1("t", 4, "Team", "t:team/checkout"))
	kinds := func(rs []graph.Record) []model.Kind {
		var out []model.Kind
		for _, r := range rs {
			out = append(out, r.Kind)
		}
		slices.Sort(out)
		return out
	}
	tests := []struct {
		kind model.Kind
		want []model.Kind
	}{
		{"Component", []model.Kind{"Component", "com.acme:Api", "io.k8s:Service", "io.systemd:Unit"}},
		{"io.k8s:Service", []model.Kind{"com.acme:Api", "io.k8s:Service"}},
		{"com.acme:Api", []model.Kind{"com.acme:Api"}},
		{"Team", []model.Kind{"Team"}},
	}
	for _, tc := range tests {
		got, err := s.Records(t.Context(), tc.kind)
		if err != nil || !slices.Equal(kinds(got), tc.want) {
			t.Errorf("Records(%s) got %v, %v, want kinds %v", tc.kind, kinds(got), err, tc.want)
		}
	}
	ms, err := s.Find(t.Context(), "checkout", "Component", 20)
	if err != nil || len(ms) != 4 {
		t.Errorf("Find in Component got %d matches, %v, want the 4 Component-line records", len(ms), err)
	}
	if ms, err = s.Find(t.Context(), "checkout", "io.k8s:Service", 20); err != nil || len(ms) != 2 {
		t.Errorf("Find in io.k8s:Service got %d matches, %v, want 2", len(ms), err)
	}
}

func TestIngestCompleteSyncOfAKindClosesItsDescendantsToo(t *testing.T) {
	t.Parallel()
	s := hierarchyStore(t)
	ingestOK(t, s, "k8s",
		obs("o1", 0, "io.k8s:Service", "k:svc/gone", attrs("tier", "1")),
		obs("o2", 0, "com.acme:Api", "a:svc/gone", attrs("tier", "2")),
		obs("o3", 0, "io.systemd:Unit", "u:svc/sibling", attrs("tier", "3")))
	// io.k8s:Service and its child close; the sibling branch stays open.
	r := ingestReq(t, s, graph.IngestRequest{Source: "k8s", Complete: []model.Kind{"io.k8s:Service"}, SyncStarted: at(10)})
	if r.Closed != 2 {
		t.Fatalf("got %+v, want the io.k8s:Service and com.acme:Api facts closed", r)
	}
	// Component covers every kind below it, the sibling included.
	r = ingestReq(t, s, graph.IngestRequest{Source: "k8s", Complete: []model.Kind{"Component"}, SyncStarted: at(20)})
	if r.Closed != 1 {
		t.Fatalf("got %+v, want the io.systemd:Unit fact closed by a complete Component sync", r)
	}
}

// Two adapters' users are one person, whichever was linked first, and stay
// one while an adapter that is down leaves its kind retired. They part when a
// kind's broader ends.
func TestSiblingKindsUnderAnIdentityKindClusterUntilABroaderEnds(t *testing.T) {
	t.Parallel()
	gh, ak := model.KindDef{Name: "com.example:User"}, model.KindDef{Name: "org.example:Account"}
	s := newStore(t, Config{Now: func() time.Time { return at(1000) }, NewID: testkit.NewSeqIDs("id-").NewID})
	syncOK(t, s, withKinds(t, []model.KindDef{gh, ak}), 1)
	isPerson := func(id string, k model.KindDef) vocab.Mapping {
		return vocab.Mapping{ID: id, Version: 1, Subject: string(k.Name), Predicate: vocab.Broader, Object: "Person", Author: vocab.SettingsAuthor, Justification: "a user is a person"}
	}
	putOK(t, s, 1, isPerson("gh", gh), isPerson("ak", ak))
	ingestOK(t, s, "src", obs("o1", 0, string(gh.Name), "g:p/1"), obs("o2", 1, string(ak.Name), "a:p/1"), obs("o3", 2, "Team", "t:t/1"))
	g, a, team := idOf(t, s, "g:p/1"), idOf(t, s, "a:p/1"), idOf(t, s, "t:t/1")
	link(t, s, sameAs(g, a, graph.Asserted, "r"), sameAs(a, team, graph.Asserted, "r"))
	want := map[string]graph.EntityID{"g:p/1": graph.EntityID(g), "a:p/1": graph.EntityID(g), "t:t/1": graph.EntityID(team)}
	wantClusters(t, s, want)
	if e, err := s.Entity(t.Context(), g); err != nil || e.Kind != model.KindPerson {
		t.Fatalf("got kind %s, %v, want Person, the kind both users share", e.Kind, err)
	}

	syncOK(t, s, withKinds(t, []model.KindDef{gh}), 2)
	link(t, s, sameAs(g, a, graph.Asserted, "r2")) // reclusters the pair
	wantClusters(t, s, want)
	if e, err := s.Entity(t.Context(), g); err != nil || e.Kind != model.KindPerson {
		t.Fatalf("with a kind retired: got kind %s, %v, want Person", e.Kind, err)
	}

	putOK(t, s, 3, isPerson("gh", gh)) // the settings drop the other's broader
	want["a:p/1"] = graph.EntityID(a)
	wantClusters(t, s, want)
}
