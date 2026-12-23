package match

import (
	"testing"
	"time"

	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
)

func hierarchy(t *testing.T) *model.Registry {
	t.Helper()
	reg, err := model.Core().Extend([]model.KindDef{
		{Name: "com.acme:Workload", Parent: model.KindComponent}, // no identity: its kinds stay apart
		{Name: "io.k8s:Service", Parent: "com.acme:Workload"},
		{Name: "io.systemd:Unit", Parent: "com.acme:Workload"},
		{Name: "com.acme:Api", Parent: "io.k8s:Service"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestCandidatesPairRecordsOfKindsThatMayJoin(t *testing.T) {
	t.Parallel()
	recs := []graph.Record{
		rec("a-comp", "checkout", model.KindComponent),
		rec("b-k8s", "checkout", "io.k8s:Service"),
		rec("c-unit", "checkout", "io.systemd:Unit"),
		rec("d-api", "checkout", "com.acme:Api"),
		rec("e-team", "checkout", model.KindTeam),
	}
	var got []string
	for _, c := range Candidates(hierarchy(t), recs, nil, nil) {
		got = append(got, string(c.A.ID)+"+"+string(c.B.ID))
	}
	// Component with each of its descendants, io.k8s:Service with com.acme:Api;
	// never io.systemd:Unit with io.k8s:Service or com.acme:Api, nor anything with Team.
	want := []string{"a-comp+b-k8s", "a-comp+c-unit", "a-comp+d-api", "b-k8s+d-api"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestHalfLifeFallsBackToTheNearestAncestorWithASetting(t *testing.T) {
	t.Parallel()
	reg := hierarchy(t)
	cfg := Config{Registry: reg, HalfLife: map[model.Kind]time.Duration{
		model.KindComponent: 5 * 24 * time.Hour,
		"io.k8s:Service":    2 * 24 * time.Hour,
	}}
	tests := []struct {
		kind model.Kind
		want time.Duration
	}{
		{"com.acme:Api", 2 * 24 * time.Hour},
		{"io.k8s:Service", 2 * 24 * time.Hour},
		{"io.systemd:Unit", 5 * 24 * time.Hour},
		{model.KindComponent, 5 * 24 * time.Hour},
		{model.KindTeam, defaultHalfLife},
	}
	for _, tc := range tests {
		if got := cfg.HalfLifeOf(tc.kind); got != tc.want {
			t.Errorf("HalfLifeOf(%s) got %v, want %v", tc.kind, got, tc.want)
		}
	}
	if got := (Config{HalfLife: map[model.Kind]time.Duration{model.KindComponent: time.Hour}}).HalfLifeOf("io.k8s:Service"); got != defaultHalfLife {
		t.Errorf("without the registry a configured kind got %v, want the default", got)
	}
}

// A pair with a kindless record decays by the other record's kind. Before,
// the first record's kind (empty, so the default) decided.
func TestRunDecaysAProposalWithAKindlessRecordByTheOtherRecordsKind(t *testing.T) {
	t.Parallel()
	g := &fake{
		recs: []graph.Record{rec("x-kindless", "", ""), rec("p-bob", "Bob", model.KindPerson)},
		links: []graph.Link{{
			ID: "P", A: "x-kindless", B: "p-bob", Kind: graph.SameAs, Status: graph.Proposed, Rule: TransparentRule,
			Deposits: []graph.Deposit{{At: t0, Weight: 0.9}},
		}},
	}
	cfg := Config{Now: func() time.Time { return t0.Add(10 * day) }, HalfLife: map[model.Kind]time.Duration{model.KindPerson: 2 * day}}
	if res := mustRun(t, g, cfg); res.Closed != 1 {
		t.Fatalf("got closed %d, want the proposal to decay on Person's two-day half-life", res.Closed)
	}
}
