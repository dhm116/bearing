package duckstore

import (
	"errors"
	"strings"
	"testing"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/graph"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

const exampleNS = "com.example"

// adapterModule is a module adapter publishes in exampleNS with terms.
func adapterModule(adapter string, terms ...vocab.Term) vocab.Module {
	return vocab.Module{Namespace: exampleNS, Version: "0.1.0", Adapter: adapter, Terms: terms}
}

func tagsTerm(domain ...string) vocab.Term {
	return vocab.Term{
		Name: "tags", Type: modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE, ValueType: modelv1alpha1.ValueType_VALUE_TYPE_STRING,
		Cardinality: modelv1alpha1.Cardinality_CARDINALITY_MANY, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE, Domain: domain,
	}
}

// exampleReg holds exampleNS's kinds Thing and Other, and its tags attribute
// of both.
func exampleReg(t *testing.T) *model.Registry {
	t.Helper()
	tags := model.Predicate{
		Name: exampleNS + ":tags", Domain: []model.Kind{exampleNS + ":Thing", exampleNS + ":Other"}, Type: modelv1alpha1.ValueType_VALUE_TYPE_STRING,
		Cardinality: modelv1alpha1.Cardinality_CARDINALITY_MANY, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE,
	}
	return withKinds(t, []model.KindDef{{Name: exampleNS + ":Thing"}, {Name: exampleNS + ":Other"}}, tags)
}

func prefixOwner(t *testing.T, s *Store, ns string) string {
	t.Helper()
	var owner string
	if err := s.db.QueryRowContext(t.Context(), `SELECT owner FROM prefix WHERE namespace = ?`, ns).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	return owner
}

func TestSyncVocabularyRecordsAnAdapterModulesPrefixUnderItsAdapter(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	if _, err := s.SyncVocabulary(t.Context(), exampleReg(t), at(1), nil, adapterModule("github")); err != nil {
		t.Fatal(err)
	}
	if got := prefixOwner(t, s, exampleNS); got != "adapter/github" {
		t.Errorf("got owner %q, want adapter/github", got)
	}
	var version, ns string
	if err := s.db.QueryRowContext(t.Context(), `SELECT module_version, namespace FROM term WHERE name = ?`, exampleNS+":Thing").Scan(&version, &ns); err != nil || version != "0.1.0" || ns != exampleNS {
		t.Errorf("got %q %q %v, want the term recorded at the module's version, in its namespace", version, ns, err)
	}
}

func TestASecondAdapterClaimingANamespaceIsRefusedUnlessPinned(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	if _, err := s.SyncVocabulary(t.Context(), model.Core(), at(1), nil, adapterModule("github")); err != nil {
		t.Fatal(err)
	}
	ghes := adapterModule("ghes")
	if errs := s.CheckModules(t.Context(), nil, []vocab.Module{ghes}); errs[0] == nil || !strings.Contains(errs[0].Error(), "belongs to adapter github") || !strings.Contains(errs[0].Error(), "adapter ghes") || strings.Contains(errs[0].Error(), "adapter/") {
		t.Errorf("unpinned: got %v, want a refusal naming both adapters", errs[0])
	}
	if _, err := s.SyncVocabulary(t.Context(), model.Core(), at(2), nil, ghes); !errors.Is(err, store.ErrVocabularyChanged) {
		t.Errorf("unpinned sync: got %v, want ErrVocabularyChanged", err)
	}
	pins := vocab.Pins{exampleNS: "ghes"}
	if errs := s.CheckModules(t.Context(), pins, []vocab.Module{adapterModule("github"), ghes}); errs[0] == nil || errs[1] != nil {
		t.Fatalf("pinned to ghes: got %v, want github refused and ghes taken", errs)
	}
	if _, err := s.SyncVocabulary(t.Context(), model.Core(), at(3), pins, ghes); err != nil {
		t.Fatal(err)
	}
	if got := prefixOwner(t, s, exampleNS); got != "adapter/ghes" {
		t.Errorf("got owner %q, want adapter/ghes", got)
	}
}

func TestTwoAdaptersClaimingANewNamespaceAtOneBootLeaveItToTheFirst(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	errs := s.CheckModules(t.Context(), nil, []vocab.Module{adapterModule("github"), adapterModule("ghes")})
	if errs[0] != nil || errs[1] == nil || !strings.Contains(errs[1].Error(), "adapter github claimed it first") {
		t.Errorf("got %v, want the second refused, naming the first", errs)
	}
}

func TestAModuleDefiningCoreTermsOrInAnOperatorNamespaceIsRefused(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	if _, err := s.SyncVocabulary(t.Context(), model.Core(), at(1), nil, vocab.Module{Namespace: "com.acme", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	for ns, want := range map[string]string{
		vocab.CoreNamespace: "may not define core terms",
		"com.acme.core":     "may not define core terms",
		"com.acme":          "belongs to the operator module",
	} {
		m := adapterModule("github")
		m.Namespace = ns
		if errs := s.CheckModules(t.Context(), nil, []vocab.Module{m}); errs[0] == nil || !strings.Contains(errs[0].Error(), want) || !strings.Contains(errs[0].Error(), "adapter github") {
			t.Errorf("%s: got %v, want a refusal containing %q and naming the adapter", ns, errs[0], want)
		}
	}
}

func TestAModuleNarrowingAStoredShapeIsRefusedNamingTheTerm(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	if _, err := s.SyncVocabulary(t.Context(), exampleReg(t), at(1), nil, adapterModule("github")); err != nil {
		t.Fatal(err)
	}
	relation := tagsTerm()
	relation.Type = modelv1alpha1.TermType_TERM_TYPE_RELATION
	one := tagsTerm(exampleNS+":Thing", exampleNS+":Other")
	one.Cardinality = modelv1alpha1.Cardinality_CARDINALITY_ONE
	thingAsAttribute := tagsTerm()
	thingAsAttribute.Name = "Thing"
	for _, tt := range []struct {
		name string
		term vocab.Term
		want string // empty: taken
	}{
		{"the same", tagsTerm(exampleNS+":Thing", exampleNS+":Other"), ""},
		{"widened to any kind", tagsTerm(), ""},
		{"a narrower domain", tagsTerm(exampleNS + ":Thing"), "no longer covers com.example:Other"},
		{"another cardinality", one, "differs from the stored shape"},
		{"another type of term", relation, "stored as TERM_TYPE_ATTRIBUTE"},
		{"a kind turned attribute", thingAsAttribute, "stored as TERM_TYPE_KIND"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			errs := s.CheckModules(t.Context(), nil, []vocab.Module{adapterModule("github", tt.term)})
			switch {
			case tt.want == "" && errs[0] != nil:
				t.Errorf("got %v, want it taken", errs[0])
			case tt.want != "" && (errs[0] == nil || !strings.Contains(errs[0].Error(), tt.want) || !strings.Contains(errs[0].Error(), "adapter github")):
				t.Errorf("got %v, want a refusal containing %q and naming the adapter", errs[0], tt.want)
			}
		})
	}
}

// A core term row's namespace column says nothing about who holds a
// namespace: only the prefix table does.
func TestTheOwnershipCheckDoesNotTrustTheNamespaceOfABareRow(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	if _, err := s.SyncVocabulary(t.Context(), model.Core(), at(1), nil); err != nil {
		t.Fatal(err)
	}
	execSQL(t, s, `UPDATE term SET namespace = '`+exampleNS+`' WHERE name = 'Team'`)
	if errs := s.CheckModules(t.Context(), nil, []vocab.Module{adapterModule("github")}); errs[0] != nil {
		t.Errorf("got %v, want the namespace free to claim", errs[0])
	}
	if _, err := s.SyncVocabulary(t.Context(), model.Core(), at(2), nil, adapterModule("github")); err != nil {
		t.Fatal(err)
	}
	if got := prefixOwner(t, s, exampleNS); got != "adapter/github" {
		t.Errorf("got owner %q, want adapter/github", got)
	}
	if errs := s.CheckModules(t.Context(), nil, []vocab.Module{adapterModule("ghes")}); errs[0] == nil {
		t.Error("got another adapter taken, want it refused")
	}
}

// Once adapters' prefix rows are written, a mapping ends only at a core or
// operator term: an adapter's term and a namespace no module holds are both
// refused.
func TestMappingsEndOnlyAtACoreOrOperatorTerm(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	reg := withKinds(t, []model.KindDef{{Name: exampleNS + ":Thing"}, {Name: stageKind}})
	if _, err := s.SyncVocabulary(t.Context(), reg, at(1), nil, adapterModule("github"), vocab.Module{Namespace: "com.acme", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	m := func(id, sub, obj string) vocab.Mapping {
		return vocab.Mapping{ID: id, Version: 1, Subject: sub, Predicate: vocab.Broader, Object: obj, Author: vocab.SettingsAuthor, Justification: "j"}
	}
	for _, tt := range []struct {
		name string
		m    vocab.Mapping
		want string // empty: taken
	}{
		{"a core term", m("thing-env", exampleNS+":Thing", "Environment"), ""},
		{"an operator term", m("thing-stage", exampleNS+":Thing", string(stageKind)), ""},
		{"an adapter's term", m("stage-thing", string(stageKind), exampleNS+":Thing"), "is an adapter's term"},
		{"no module's", m("stage-nowhere", string(stageKind), "com.nowhere:Thing"), "no module holds"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := s.PutMappings(t.Context(), []vocab.Mapping{tt.m}, at(2))
			switch {
			case tt.want == "" && err != nil:
				t.Errorf("got %v, want it taken", err)
			case tt.want != "" && (!errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("got %v, want ErrVocabularyChanged containing %q", err, tt.want)
			}
		})
	}
}

// A suggestion's author is the adapter that sent it, whatever the suggestion
// says, and its id is namespaced by that adapter, so it can neither take a
// settings id nor pass as a settings mapping.
func TestASuggestionsAuthorAndIDComeFromItsAdapter(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("team-label", 1, ownerOf, false))
	forged := ownerRule("team-label", 2, "k:team/{{ .owner }}", false) // the settings rule's id and author
	if err := s.PutSuggestions(t.Context(), "kubernetes", []vocab.Mapping{forged}, at(1)); err != nil {
		t.Fatal(err)
	}
	var author, status string
	if err := s.db.QueryRow(`SELECT author, status FROM mapping WHERE id = 'kubernetes/team-label'`).Scan(&author, &status); err != nil || author != "kubernetes" || status != "proposed" {
		t.Errorf("got %q %q %v, want the suggestion stored under the adapter's name, proposed", author, status, err)
	}
	if got := mappingRows(t, s, "team-label"); len(got) != 1 || got[0].version != 1 || got[0].to != "-" {
		t.Errorf("the settings rule: got %v, want version 1 still open", got)
	}
	if err := s.PutSuggestions(t.Context(), vocab.SettingsAuthor, []vocab.Mapping{forged}, at(2)); err == nil || !strings.Contains(err.Error(), "adapter settings refused") {
		t.Errorf("got %v, want settings refused as an adapter", err)
	}
	if got := mappingRows(t, s, "settings/team-label"); len(got) != 0 {
		t.Errorf("got %v, want nothing stored for settings", got)
	}
}

// A new proposed version of an accepted suggestion waits beside the version in
// force: the accepted rule keeps running and its facts stay open, and
// rejecting the new version leaves it so.
func TestAProposedSuggestionNeverEndsAnAcceptedOne(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	const id = "kubernetes/team-label"
	if err := s.PutSuggestions(t.Context(), "kubernetes", []vocab.Mapping{ownerRule("team-label", 1, ownerOf, false)}, at(0)); err != nil {
		t.Fatal(err)
	}
	decideOK(t, s, "accept", graph.MappingAccept, id, 0)
	ingestOK(t, s, "gh", obs("o1", 1, "Component", apiKey, team("payments")))
	if err := s.PutSuggestions(t.Context(), "kubernetes", []vocab.Mapping{ownerRule("team-label", 2, "k:team/{{ .owner }}", false)}, at(2)); err != nil {
		t.Fatal(err)
	}
	if got := openMappingIDs(t, s, graph.Asserted); len(got) != 1 || got[0] != id {
		t.Fatalf("got %v in force, want version 1 still", got)
	}
	ingestOK(t, s, "gh", obs("o2", 3, "Component", "k:component/db", team("platform")))
	wantOwners(t, s,
		"api payments asserted [1,open) o1:"+id+"@1",
		"db platform asserted [3,open) o2:"+id+"@1")
	if err := s.DecideMapping(t.Context(), graph.MappingDecision{ID: "no", Kind: graph.MappingReject, MappingID: id, Version: 2, Actor: "local:501", Reason: "keep v1", At: at(4)}); err != nil {
		t.Fatal(err)
	}
	if got := openMappingIDs(t, s, graph.Asserted); len(got) != 1 {
		t.Errorf("after rejecting version 2: got %v in force, want version 1", got)
	}
	wantOwners(t, s,
		"api payments asserted [1,open) o1:"+id+"@1",
		"db platform asserted [3,open) o2:"+id+"@1")
}

func TestMappingsReturnsAtMostTheLimit(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	putOK(t, s, 0, ownerRule("a", 1, ownerOf, false), ownerRule("b", 1, ownerOf, false), ownerRule("c", 1, ownerOf, false))
	got, err := s.Mappings(t.Context(), graph.MappingFilter{Limit: 2})
	if err != nil || len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("got %v, %v, want a and b", got, err)
	}
}

func TestCheckModulesReportsAStoreItCannotRead(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	execSQL(t, s, `DROP TABLE prefix`)
	errs := s.CheckModules(t.Context(), nil, []vocab.Module{adapterModule("github")})
	if errs[0] == nil || !strings.Contains(errs[0].Error(), "prefix") {
		t.Errorf("got %v, want the failed read reported", errs[0])
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	if errs := s.CheckModules(t.Context(), nil, []vocab.Module{adapterModule("github")}); errs[0] == nil || !strings.Contains(errs[0].Error(), "check modules") {
		t.Errorf("got %v, want the closed store reported", errs[0])
	}
}

// The operator module claims its namespace in the check, so an adapter module
// in it is refused on a store with no prefix row for it yet.
func TestCheckModulesOnAFreshStoreRefusesTheOperatorsNamespace(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	m := adapterModule("github")
	m.Namespace = "com.acme"
	errs := s.CheckModules(t.Context(), nil, []vocab.Module{{Namespace: "com.acme", Version: "1"}, m})
	if errs[0] != nil || errs[1] == nil || !strings.Contains(errs[1].Error(), "belongs to the operator module") {
		t.Errorf("got %v, want the operator taken and the adapter refused", errs)
	}
	if _, err := s.SyncVocabulary(t.Context(), model.Core(), at(1), nil, vocab.Module{Namespace: "com.acme", Version: "1"}, m); !errors.Is(err, store.ErrVocabularyChanged) {
		t.Errorf("sync: got %v, want ErrVocabularyChanged", err)
	}
}

// The operator module cannot take a namespace an adapter holds, and the
// refusal names the adapter, not its stored owner.
func TestTheOperatorModuleCannotTakeAnAdaptersNamespace(t *testing.T) {
	t.Parallel()
	s := ingestStore(t)
	if _, err := s.SyncVocabulary(t.Context(), model.Core(), at(1), nil, adapterModule("github")); err != nil {
		t.Fatal(err)
	}
	_, err := s.SyncVocabulary(t.Context(), model.Core(), at(2), nil, vocab.Module{Namespace: exampleNS, Version: "1"})
	if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "belongs to adapter github, not the operator module") || strings.Contains(err.Error(), "adapter/") {
		t.Errorf("got %v, want a refusal naming adapter github", err)
	}
}
