package match

import (
	"testing"

	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
)

func rec(id, name string, kind model.Kind, keys ...model.Key) graph.Record {
	return graph.Record{ID: graph.EntityID(id), Cluster: graph.EntityID(id), Kind: kind, Name: name, Keys: keys}
}

func TestCandidatesFindsCandidatePairs(t *testing.T) {
	members := map[graph.EntityID]map[graph.EntityID]bool{
		"g-sre": {"p1": true, "p2": true},
		"k-rel": {"p2": true},
	}
	recs := []graph.Record{
		rec("g-pay", "payments", model.KindTeam),
		rec("d-pay", "Payments", model.KindTeam),
		rec("t-pay", "payments-team", model.KindTeam),
		rec("g-roll", "payroll", model.KindTeam),
		rec("g-sre", "sre", model.KindTeam),
		rec("k-rel", "reliability", model.KindTeam),
		rec("person", "payments", model.KindPerson),
	}
	recs[2].Cluster = "g-pay" // already joined to g-pay
	skip := func(a, b graph.EntityID) bool { return a == "d-pay" && b == "g-roll" }

	var got []string
	for _, c := range Candidates(model.Core(), recs, members, skip) {
		got = append(got, string(c.A.ID)+"+"+string(c.B.ID))
	}
	want := []string{"d-pay+g-pay", "g-sre+k-rel", "d-pay+t-pay"}
	// sort-independent comparison
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	have := map[string]bool{}
	for _, g := range got {
		have[g] = true
	}
	for _, w := range want {
		if !have[w] {
			t.Errorf("missing %s in %v", w, got)
		}
	}
}

func TestCandidatesSkipsSameClusterAndOtherKinds(t *testing.T) {
	a, b := rec("a", "payments", model.KindTeam), rec("b", "payments", model.KindTeam)
	b.Cluster = "a"
	if got := Candidates(model.Core(), []graph.Record{a, b}, nil, nil); len(got) != 0 {
		t.Fatalf("same cluster: got %v", got)
	}
	c := rec("c", "payments", model.KindPerson)
	if got := Candidates(model.Core(), []graph.Record{a, c}, nil, nil); len(got) != 0 {
		t.Fatalf("other kind: got %v", got)
	}
}

func TestCandidatesSkipKindlessRecords(t *testing.T) {
	a, b := rec("a", "payments", ""), rec("b", "payments", "")
	if got := Candidates(model.Core(), []graph.Record{a, b}, nil, nil); len(got) != 0 {
		t.Fatalf("got %v, want no pairs of kindless records", got)
	}
}

// A pair is worth scoring only when their clusters may join: a proposal a
// person could not accept is noise.
func TestCandidatesPairSiblingsOnlyWhereTheirClustersMayJoin(t *testing.T) {
	reg, err := model.Core().Extend([]model.KindDef{
		{Name: "com.example:User", Parent: model.KindPerson},
		{Name: "org.example:Account", Parent: model.KindPerson},
		{Name: "com.acme:Workload", Parent: model.KindComponent},
		{Name: "io.k8s:Deployment", Parent: "com.acme:Workload"},
		{Name: "io.k8s:StatefulSet", Parent: "com.acme:Workload"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog := rec("catalog", "checkout", model.KindComponent)
	catalog.Cluster = "deploy"
	recs := []graph.Record{
		rec("gh", "jane", "com.example:User"), rec("ak", "jane", "org.example:Account"),
		rec("deploy", "web", "io.k8s:Deployment"), catalog, rec("stateful", "checkout", "io.k8s:StatefulSet"),
	}
	got := Candidates(reg, recs, nil, nil)
	if len(got) != 1 || got[0].A.ID != "ak" || got[0].B.ID != "gh" {
		t.Fatalf("got %v, want only the two users: the catalog record's cluster holds a Deployment", got)
	}
}
