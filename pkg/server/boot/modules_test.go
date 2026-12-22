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
	s := &Settings{Adapters: []AdapterSettings{{Name: "kube"}, {Name: "git"}, {Name: "bad"}, {Name: "shape"}}}
	thing := &adapterv1alpha1.VocabularyTerm{Name: "Thing", Type: modelv1alpha1.TermType_TERM_TYPE_KIND}
	other := &adapterv1alpha1.VocabularyTerm{Name: "Other", Type: modelv1alpha1.TermType_TERM_TYPE_KIND}
	mod := func(ns string, terms ...*adapterv1alpha1.VocabularyTerm) adapter.DescribeResult {
		return adapter.DescribeResult{Module: &adapterv1alpha1.VocabularyModule{
			Namespace: ns, Version: "1", Terms: terms,
			Source: &adapterv1alpha1.ModuleSource{Repo: "https://example.test/r", Path: "module.yaml", Commit: strings.Repeat("a", 40)},
		}}
	}
	plans := []sourcePlan{planFor("k1", "kube"), planFor("k2", "kube"), planFor("g1", "git"), planFor("g2", "git"), planFor("b1", "bad"), planFor("n1", "none"), planFor("s1", "shape"), planFor("s2", "shape")}
	tags := func(card modelv1alpha1.Cardinality) *adapterv1alpha1.VocabularyTerm {
		return &adapterv1alpha1.VocabularyTerm{Name: "tags", Type: modelv1alpha1.TermType_TERM_TYPE_RELATION, Cardinality: card, Conflict: 1}
	}
	described := []adapter.DescribeResult{
		mod("io.k8s", thing), mod("io.k8s", thing, other), // a newer source adds a term
		mod("com.github", thing), mod("com.gitlab", thing), // two namespaces for one adapter
		mod("com.bad.core", thing), // a namespace that would read as core:
		{},
		mod("io.shape", tags(1)), mod("io.shape", tags(2)), // one term, two shapes
	}
	pubs, refused := adapterModules(s, plans, described)
	if len(pubs) != 1 || pubs[0].module.Adapter != "kube" || len(pubs[0].module.Terms) != 2 || !slices.Equal(pubs[0].sources, []string{"k1", "k2"}) ||
		pubs[0].module.Source.Commit != strings.Repeat("a", 40) || pubs[0].module.Source.VerifiedBy != vocab.SelfReported {
		t.Fatalf("got %+v, want kube's module with both terms, from k1 and k2, with its source, self-reported", pubs)
	}
	if err := refused["git"]; err == nil || !strings.Contains(err.Error(), "source g2") || !strings.Contains(err.Error(), "an adapter has one namespace") {
		t.Errorf("git: got %v, want two namespaces refused, naming the source", err)
	}
	if err := refused["shape"]; err == nil || !strings.Contains(err.Error(), "source s2") || !strings.Contains(err.Error(), "source s1") || !strings.Contains(err.Error(), "term tags has another shape") {
		t.Errorf("shape: got %v, want the second shape refused, naming both sources", err)
	}
	if err := refused["bad"]; err == nil || !strings.Contains(err.Error(), "source b1") {
		t.Errorf("bad: got %v, want the module refused, naming the source", err)
	}
}

func TestWithModuleAddsAdapterKindsWithoutParentsAndPredicatesWithTheirShapes(t *testing.T) {
	t.Parallel()
	m := vocab.Module{Namespace: "io.k8s", Version: "1", Terms: []vocab.Term{
		{
			Name: "depends_on", Type: modelv1alpha1.TermType_TERM_TYPE_RELATION, Cardinality: modelv1alpha1.Cardinality_CARDINALITY_MANY,
			Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE, Domain: []string{"io.k8s:Deployment"}, Range: []string{"io.k8s:Deployment", "CloudResource"},
		},
		{Name: "Deployment", Type: modelv1alpha1.TermType_TERM_TYPE_KIND, Identity: true}, // an adapter's kind never carries it
	}}
	reg, err := model.Core().WithModule(m)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := reg.Predicate("io.k8s:depends_on")
	if !reg.Valid("io.k8s:Deployment") || reg.Parent("io.k8s:Deployment") != "" || !ok || !p.Relation || len(p.Range) != 2 {
		t.Errorf("got kind %v (parent %q) and %+v, want the kind with no parent and the relation's shape", reg.Valid("io.k8s:Deployment"), reg.Parent("io.k8s:Deployment"), p)
	}
	if reg.Identity("io.k8s:Deployment") {
		t.Error("got an adapter's kind with identity, want it dropped")
	}
	m.Terms[0].Range = []string{"io.k8s:Nothing"}
	if _, err := model.Core().WithModule(m); err == nil {
		t.Error("got a range naming no kind taken, want it refused")
	}
}

func TestSuggestionsAreCheckedAsSettingsMappingsAreAndStartAtTheModule(t *testing.T) {
	t.Parallel()
	m := vocab.Module{Namespace: "io.k8s", Version: "1", Adapter: "kube", Terms: []vocab.Term{{Name: "Deployment", Type: modelv1alpha1.TermType_TERM_TYPE_KIND}}}
	reg, err := model.Core().WithModule(m)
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
	if _, err := suggestionsOf(names, reg, published{module: m, suggestions: make([]*adapterv1alpha1.MappingSuggestion, vocab.MaxModuleTerms+1)}); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("too many suggestions: got %v, want them refused", err)
	}
	for _, tt := range []struct {
		name string
		sg   *adapterv1alpha1.MappingSuggestion
		want string
	}{
		{"another namespace's subject", &adapterv1alpha1.MappingSuggestion{Id: "x", Version: 1, Subject: "Component", Predicate: "broader", Object: "Team"}, "not a term of the adapter's module"},
		{"no version", &adapterv1alpha1.MappingSuggestion{Id: "x", Subject: "io.k8s:Deployment", Predicate: "broader", Object: "Component"}, "version must be 1 or more"},
		{"a broader to a predicate", &adapterv1alpha1.MappingSuggestion{Id: "x", Version: 1, Subject: "io.k8s:Deployment", Predicate: "broader", Object: "owned_by"}, "relates two kinds"},
		{"a long justification", &adapterv1alpha1.MappingSuggestion{Id: "x", Version: 1, Subject: "io.k8s:Deployment", Predicate: "broader", Object: "Component", Justification: strings.Repeat("j", 1025)}, "at most 1024 bytes"},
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
	reg, err := model.Core().WithModule(m)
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

// An adapter that does not answer Describe has no module this boot: Bearing
// warns, naming the source, keeps it idle and boots on.
func TestAssembleBootsOnWhenAnAdapterDoesNotAnswerDescribe(t *testing.T) {
	installCapture()
	w := newWorld(t, nil)
	w.env[downEnv] = "1"
	r := w.assemble(t)
	defer r.Close()
	if len(r.ActiveKinds["github-acme"]) != 0 {
		t.Errorf("got %v active, want the source idle", r.ActiveKinds["github-acme"])
	}
	if got := logs.all(); !strings.Contains(got, "did not answer Describe") || !strings.Contains(got, "bearing.source=github-acme") {
		t.Errorf("the log does not name the source:\n%s", got)
	}
}

// Settings that name a module's terms wait while that module is absent: the
// mapping, an alias and a half-life are held with a warning, and the stored
// mapping is neither refused nor ended. When the module is back it is in
// force as before.
func TestSettingsNamingAnAbsentModuleAreHeldNotEnded(t *testing.T) {
	installCapture()
	w := newWorld(t, func(s *Settings) {
		s.Store.URL = "duckdb://" + filepath.Join(filepath.Dir(s.Adapters[0].Declaration), "store.duckdb")
		s.Vocabulary.Aliases = map[string]string{"stubby": stubNS}
		s.Mappings = []MappingSettings{{ID: "thing-component", Version: 1, Subject: "stubby:Thing", Predicate: "broader", Object: "Component", Justification: "a Thing runs"}}
		s.Matching.HalfLife = map[string]string{"stubby:Thing": "P30D"}
	})
	file := strings.TrimPrefix(w.settings.Store.URL, "duckdb://")
	open := func() int {
		t.Helper()
		return len(dbRows(t, file, `SELECT id FROM mapping WHERE id = 'thing-component' AND valid_to IS NULL AND status = 'asserted'`))
	}
	w.env[moduleEnv] = stubNS
	w.assemble(t).Close()
	if n := open(); n != 1 {
		t.Fatalf("with the module: got %d rows in force, want 1", n)
	}
	w.env[downEnv] = "1"
	w.assemble(t).Close()
	if n := open(); n != 1 {
		t.Errorf("with the module absent: got %d rows in force, want the mapping kept", n)
	}
	got := logs.all()
	for _, want := range []string{"bearing.mapping=thing-component", "bearing.alias=stubby", "a matching half-life names a module"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log has no %q:\n%s", want, got)
		}
	}
	delete(w.env, downEnv)
	w.assemble(t).Close()
	if n := open(); n != 1 {
		t.Errorf("with the module back: got %d rows in force, want 1", n)
	}
}

// While a module is absent, only names in a namespace a refused or absent
// adapter holds, or a pinned one, wait: a typo still stops the start.
func TestADegradedBootStillRefusesANamespaceNobodyHolds(t *testing.T) {
	w := newWorld(t, func(s *Settings) {
		s.Mappings = []MappingSettings{{ID: "typo", Version: 1, Subject: "io.goauthentk:User", Predicate: "broader", Object: "Person", Justification: "a typo"}}
	})
	w.env[downEnv] = "1"
	if _, err := Assemble(t.Context(), w.settings, Env{Getenv: w.getenv}); err == nil || !strings.Contains(err.Error(), "io.goauthentk") {
		t.Errorf("got %v, want the typo refused, naming it", err)
	}
	// Pinned, the namespace is one an absent adapter may publish: it waits.
	w.settings.Vocabulary.Namespaces = []NamespacePin{{Namespace: "io.goauthentk", Adapter: "github"}}
	r, err := Assemble(t.Context(), w.settings, Env{Getenv: w.getenv})
	if err != nil {
		t.Fatalf("pinned: got %v, want the mapping held", err)
	}
	r.Close()
}
