package boot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	adapterv1alpha1 "bearing.example/gen/go/bearing/adapter/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/telemetry"
	"bearing.example/pkg/vocab"
)

const stubNS = "com.example.stub"

func TestAssembleTakesTheModuleFromDescribeAndStoresItsSuggestionsProposed(t *testing.T) {
	w := newWorld(t, nil)
	w.env[moduleEnv] = stubNS
	r := w.assemble(t)
	defer r.Close()
	if !r.st.Graph().Vocabulary().Valid(stubNS + ":Thing") {
		t.Error("got the module's kind missing from the vocabulary")
	}
	if len(r.ActiveKinds["github-acme"]) == 0 {
		t.Error("got the source idle, want it run")
	}
	ms, err := r.st.Graph().Mappings(t.Context(), graph.MappingFilter{Status: graph.Proposed})
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 1 || ms[0].ID != "github/thing-is-component" || ms[0].Author != "github" || ms[0].Subject != stubNS+":Thing" || ms[0].Object != "Component" {
		t.Fatalf("got %+v, want the suggestion proposed under the adapter's name", ms)
	}
}

// A module that defines core terms is refused, naming its source, and Bearing
// boots without that source.
func TestAssembleRefusesAModuleDefiningCoreTermsAndBootsWithoutItsSource(t *testing.T) {
	installCapture()
	w := newWorld(t, nil)
	w.env[moduleEnv] = vocab.CoreNamespace
	r := w.assemble(t)
	defer r.Close()
	if len(r.ActiveKinds["github-acme"]) != 0 {
		t.Errorf("got %v active, want the source idle", r.ActiveKinds["github-acme"])
	}
	if r.st.Graph().Vocabulary().Valid(model.Kind(vocab.CoreNamespace + ":Thing")) {
		t.Error("got the refused module's kind in the vocabulary")
	}
	got := logs.all()
	if !strings.Contains(got, "source github-acme: adapter github's module refused") || !strings.Contains(got, "may not define core terms") {
		t.Errorf("the log does not name the source and why:\n%s", got)
	}
}

// Names config may write come from the loaded modules, so a module with no
// kinds yet can still be aliased.
func TestNewNamesTakesItsNamespacesFromTheLoadedModules(t *testing.T) {
	w := newWorld(t, func(s *Settings) { s.Vocabulary.Aliases = map[string]string{"stubby": stubNS} })
	w.env[moduleEnv], w.env[bareEnv] = stubNS, "1"
	w.assemble(t).Close()
}

// twoAdapters is w with a second adapter, ghes, running the same stub (and so
// publishing the same module) for a source of its own.
func twoAdapters(t *testing.T, pins ...NamespacePin) *world {
	t.Helper()
	w := newWorld(t, func(s *Settings) {
		ghes := s.Adapters[0]
		ghes.Name = "ghes"
		b, err := os.ReadFile(ghes.Declaration)
		if err != nil {
			t.Fatal(err)
		}
		ghes.Declaration = filepath.Join(filepath.Dir(ghes.Declaration), "ghes.json")
		if err := os.WriteFile(ghes.Declaration, []byte(strings.Replace(string(b), `"name": "github"`, `"name": "ghes"`, 1)), 0o600); err != nil { //nolint:gosec // G703: a path under the test directory
			t.Fatal(err)
		}
		s.Adapters = append(s.Adapters, ghes)
		src, err := json.Marshal(map[string]any{
			"apiVersion": "bearing/v1alpha1", "kind": "Source", "metadata": map[string]any{"name": "ghes-acme"},
			"spec": map[string]any{"adapter": "ghes", "schedule": "PT1H", "settings": map[string]any{"org": "acme"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		s.Sources = append(s.Sources, src)
		s.Vocabulary.Namespaces = pins
	})
	w.env[moduleEnv] = stubNS
	return w
}

func TestASecondAdapterClaimingANamespaceIsRefusedAtBootUnlessPinned(t *testing.T) {
	installCapture()
	r := twoAdapters(t).assemble(t)
	idle := len(r.ActiveKinds["ghes-acme"]) == 0
	ran := len(r.ActiveKinds["github-acme"]) > 0
	r.Close()
	if !idle || !ran {
		t.Errorf("unpinned: got ghes idle %v and github running %v, want both", idle, ran)
	}
	if got := logs.all(); !strings.Contains(got, "source ghes-acme") || !strings.Contains(got, "adapter github claimed it first") {
		t.Errorf("the log does not name the refused source and the first claimant:\n%s", got)
	}
	r = twoAdapters(t, NamespacePin{Namespace: stubNS, Adapter: "ghes"}).assemble(t)
	defer r.Close()
	if len(r.ActiveKinds["ghes-acme"]) == 0 || len(r.ActiveKinds["github-acme"]) != 0 {
		t.Errorf("pinned to ghes: got %v, want ghes running and github idle", r.ActiveKinds)
	}
}

// planFor is a plan for source run by adapter, for the unit tests below.
func planFor(source, adapterName string) sourcePlan {
	return sourcePlan{name: source, decl: &modelv1alpha1.AdapterDeclaration{Name: adapterName}}
}

func TestAdapterModulesTakeEveryTermAnAdaptersSourcesPublishAndOneNamespace(t *testing.T) {
	t.Parallel()
	s := &Settings{Adapters: []AdapterSettings{{Name: "kube"}, {Name: "git"}, {Name: "bad"}}}
	thing := &adapterv1alpha1.VocabularyTerm{Name: "Thing", Type: modelv1alpha1.TermType_TERM_TYPE_KIND}
	other := &adapterv1alpha1.VocabularyTerm{Name: "Other", Type: modelv1alpha1.TermType_TERM_TYPE_KIND}
	mod := func(ns string, terms ...*adapterv1alpha1.VocabularyTerm) adapter.DescribeResult {
		return adapter.DescribeResult{Module: &adapterv1alpha1.VocabularyModule{
			Namespace: ns, Version: "1", Terms: terms,
			Source: &adapterv1alpha1.ModuleSource{Repo: "https://example.test/r", Commit: "abc"},
		}}
	}
	plans := []sourcePlan{planFor("k1", "kube"), planFor("k2", "kube"), planFor("g1", "git"), planFor("g2", "git"), planFor("b1", "bad"), planFor("n1", "none")}
	described := []adapter.DescribeResult{
		mod("io.k8s", thing), mod("io.k8s", thing, other), // a newer source adds a term
		mod("com.github", thing), mod("com.gitlab", thing), // two namespaces for one adapter
		mod("com.bad.core", thing), // a namespace that would read as core:
		{},
	}
	pubs, refused := adapterModules(s, plans, described)
	if len(pubs) != 1 || pubs[0].module.Adapter != "kube" || len(pubs[0].module.Terms) != 2 || !slices.Equal(pubs[0].sources, []string{"k1", "k2"}) ||
		pubs[0].module.Source.Commit != "abc" {
		t.Fatalf("got %+v, want kube's module with both terms, from k1 and k2, with its source", pubs)
	}
	if err := refused["git"]; err == nil || !strings.Contains(err.Error(), "source g2") || !strings.Contains(err.Error(), "an adapter has one namespace") {
		t.Errorf("git: got %v, want two namespaces refused, naming the source", err)
	}
	if err := refused["bad"]; err == nil || !strings.Contains(err.Error(), "source b1") {
		t.Errorf("bad: got %v, want the module refused, naming the source", err)
	}
}

func TestWithModuleAddsKindsWithoutParentsAndPredicatesWithTheirShapes(t *testing.T) {
	t.Parallel()
	m := vocab.Module{Namespace: "io.k8s", Version: "1", Terms: []vocab.Term{
		{
			Name: "depends_on", Type: modelv1alpha1.TermType_TERM_TYPE_RELATION, Cardinality: modelv1alpha1.Cardinality_CARDINALITY_MANY,
			Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE, Domain: []string{"io.k8s:Deployment"}, Range: []string{"io.k8s:Deployment", "CloudResource"},
		},
		{Name: "Deployment", Type: modelv1alpha1.TermType_TERM_TYPE_KIND},
	}}
	reg, err := withModule(model.Core(), m)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := reg.Predicate("io.k8s:depends_on")
	if !reg.Valid("io.k8s:Deployment") || reg.Parent("io.k8s:Deployment") != "" || !ok || !p.Relation || len(p.Range) != 2 {
		t.Errorf("got kind %v (parent %q) and %+v, want the kind with no parent and the relation's shape", reg.Valid("io.k8s:Deployment"), reg.Parent("io.k8s:Deployment"), p)
	}
	m.Terms[0].Range = []string{"io.k8s:Nothing"}
	if _, err := withModule(model.Core(), m); err == nil {
		t.Error("got a range naming no kind taken, want it refused")
	}
}

func TestSuggestionsAreCheckedAsSettingsMappingsAreAndStartAtTheModule(t *testing.T) {
	t.Parallel()
	m := vocab.Module{Namespace: "io.k8s", Version: "1", Adapter: "kube", Terms: []vocab.Term{{Name: "Deployment", Type: modelv1alpha1.TermType_TERM_TYPE_KIND}}}
	reg, err := withModule(model.Core(), m)
	if err != nil {
		t.Fatal(err)
	}
	names, err := vocab.NewNames([]string{"io.k8s"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ok := []*adapterv1alpha1.MappingSuggestion{
		{Id: "deploy-component", Version: 1, Subject: "io.k8s:Deployment", Predicate: "broader", Object: "Component"},
		{Id: "deploy-team", Version: 2, Subject: "io.k8s:Deployment", Predicate: "derives", Object: "owned_by", TargetKind: "Team", Key: "k:team/{{ .team }}", Justification: "the label"},
	}
	got, err := suggestionsOf(names, reg, published{module: m, suggestions: ok})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Justification != "suggested by the kube adapter" || got[1].Version != 2 || got[1].Rule == nil || got[1].Rule.TargetKind != "Team" {
		t.Errorf("got %+v, want both, the first with a default justification and the rule with its body", got)
	}
	for _, tt := range []struct {
		name string
		sg   *adapterv1alpha1.MappingSuggestion
		want string
	}{
		{"another namespace's subject", &adapterv1alpha1.MappingSuggestion{Id: "x", Version: 1, Subject: "Component", Predicate: "broader", Object: "Team"}, "not a term of the adapter's module"},
		{"no version", &adapterv1alpha1.MappingSuggestion{Id: "x", Subject: "io.k8s:Deployment", Predicate: "broader", Object: "Component"}, "version must be 1 or more"},
		{"a broader to a predicate", &adapterv1alpha1.MappingSuggestion{Id: "x", Version: 1, Subject: "io.k8s:Deployment", Predicate: "broader", Object: "owned_by"}, "relates two kinds"},
		{"a rule with no key", &adapterv1alpha1.MappingSuggestion{Id: "x", Version: 1, Subject: "io.k8s:Deployment", Predicate: "derives", Object: "owned_by", TargetKind: "Team"}, "key is required"},
	} {
		if _, err := suggestionsOf(names, reg, published{module: m, suggestions: []*adapterv1alpha1.MappingSuggestion{tt.sg}}); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got %v, want an error containing %q", tt.name, err, tt.want)
		}
	}
}

// A suggestion boot cannot take is logged, naming the adapter and its
// sources, and costs only that adapter's suggestions.
func TestPutSuggestionsLogsARefusalNamingTheAdapterAndGoesOn(t *testing.T) {
	installCapture()
	st, err := store.Open(t.Context(), store.Config{URL: "mem://"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	m := vocab.Module{Namespace: "io.k8s", Version: "1", Adapter: "kube-refused", Terms: []vocab.Term{{Name: "Deployment", Type: modelv1alpha1.TermType_TERM_TYPE_KIND}}}
	good := m
	good.Adapter = "kube-taken"
	reg, err := withModule(model.Core(), m)
	if err != nil {
		t.Fatal(err)
	}
	names, err := vocab.NewNames([]string{"io.k8s"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	broader := &adapterv1alpha1.MappingSuggestion{Id: "deploy-component", Version: 1, Subject: "io.k8s:Deployment", Predicate: "broader", Object: "Component"}
	outside := &adapterv1alpha1.MappingSuggestion{Id: "team-component", Version: 1, Subject: "Team", Predicate: "broader", Object: "Component"}
	putSuggestions(t.Context(), telemetry.Logger(pkgName), st, names, reg, []published{
		{module: m, suggestions: []*adapterv1alpha1.MappingSuggestion{broader, outside}, sources: []string{"k1", "k2"}},
		{module: good, suggestions: []*adapterv1alpha1.MappingSuggestion{broader}, sources: []string{"k3"}},
	}, time.Unix(1, 0))
	if got := logs.all(); !strings.Contains(got, "bearing.adapter=kube-refused") || !strings.Contains(got, "bearing.source=k1, k2") {
		t.Errorf("the log does not name the refused adapter and its sources:\n%s", got)
	}
	ms, err := st.Graph().Mappings(t.Context(), graph.MappingFilter{})
	if err != nil || len(ms) != 1 || ms[0].ID != "kube-taken/deploy-component" {
		t.Errorf("got %+v, %v, want only the other adapter's suggestion", ms, err)
	}
}

// On a fresh store an adapter module in the operator's namespace is refused
// before anything is written, so Bearing boots without its source rather than
// stop at the vocabulary sync.
func TestAssembleOnAFreshStoreRefusesAnAdapterModuleInTheOperatorsNamespace(t *testing.T) {
	installCapture()
	w := newWorld(t, nil)
	w.useOperator(t, k8sService)
	w.env[moduleEnv] = "com.acme"
	r, err := Assemble(t.Context(), w.settings, w.boot(nil))
	if err != nil {
		t.Fatalf("got %v, want Bearing to boot without the source", err)
	}
	defer r.Close()
	if len(r.ActiveKinds["github-acme"]) != 0 {
		t.Errorf("got %v active, want the source idle", r.ActiveKinds["github-acme"])
	}
	if got := logs.all(); !strings.Contains(got, "namespace com.acme belongs to the operator module") || !strings.Contains(got, "source github-acme") {
		t.Errorf("the log does not name the source and the operator's namespace:\n%s", got)
	}
	// A pin of the operator's namespace is refused outright.
	w.settings.Vocabulary.Namespaces = []NamespacePin{{Namespace: "com.acme", Adapter: "github"}}
	if _, err := Assemble(t.Context(), w.settings, w.boot(nil)); err == nil || !strings.Contains(err.Error(), "operator module's namespace") {
		t.Errorf("got %v, want a pin of the operator's namespace refused", err)
	}
}
