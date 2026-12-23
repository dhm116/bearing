package duckstore

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"bearing.example/internal/testkit"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/model"
	"bearing.example/pkg/store"
	"bearing.example/pkg/vocab"
)

var (
	svc    = model.KindDef{Name: "com.acme:Service", Parent: model.KindComponent}
	api    = model.KindDef{Name: "com.acme:Api", Parent: "com.acme:Service"}
	unit   = model.KindDef{Name: "io.systemd:Unit", Parent: model.KindComponent}
	attrP  = model.Predicate{Name: "pager_rota", Type: modelv1alpha1.ValueType_VALUE_TYPE_STRING, Cardinality: modelv1alpha1.Cardinality_CARDINALITY_ONE, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_ONE}
	relP   = model.Predicate{Name: "routes_to", Relation: true, Domain: []model.Kind{"com.acme:Service", "io.systemd:Unit"}, Range: []model.Kind{"com.acme:Service"}, Cardinality: modelv1alpha1.Cardinality_CARDINALITY_MANY, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET}
	anyRel = model.Predicate{Name: "routes_to", Relation: true, Cardinality: modelv1alpha1.Cardinality_CARDINALITY_MANY, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET}
)

func withKinds(t *testing.T, kinds []model.KindDef, preds ...model.Predicate) *model.Registry {
	t.Helper()
	r, err := model.Core().Extend(kinds, preds)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func syncOK(t *testing.T, s *Store, r *model.Registry, n int) *model.Registry {
	t.Helper()
	read, err := s.SyncVocabulary(t.Context(), r, at(n), nil, testkit.ModulesOf(r)...)
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func retiredNull(t *testing.T, s *Store, kind string) bool {
	t.Helper()
	var ts *time.Time
	if err := s.db.QueryRowContext(t.Context(), `SELECT retired_at FROM term WHERE name = ?`, kind).Scan(&ts); err != nil {
		t.Fatal(err)
	}
	return ts == nil
}

func TestSyncVocabularyWritesRowsOnceAndRebootChangesNothing(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	r := withKinds(t, []model.KindDef{svc, api, unit}, attrP, relP)
	syncOK(t, s, r, 1)
	var kinds, preds int
	count := func() {
		t.Helper()
		if err := s.db.QueryRowContext(t.Context(), `SELECT count(*) FILTER (type = 'TERM_TYPE_KIND'), count(*) FILTER (type <> 'TERM_TYPE_KIND') FROM term`).Scan(&kinds, &preds); err != nil {
			t.Fatal(err)
		}
	}
	count()
	if kinds != len(r.Kinds()) || preds != len(r.Predicates()) {
		t.Fatalf("got %d kinds and %d predicates, want %d and %d", kinds, preds, len(r.Kinds()), len(r.Predicates()))
	}
	read := syncOK(t, s, r, 2)
	wantK, wantP := kinds, preds
	count()
	if kinds != wantK || preds != wantP {
		t.Fatalf("reboot changed row counts to %d and %d, want %d and %d", kinds, preds, wantK, wantP)
	}
	var addedAt time.Time
	if err := s.db.QueryRowContext(t.Context(), `SELECT added_at FROM term WHERE name = 'com.acme:Api'`).Scan(&addedAt); err != nil || !addedAt.Equal(at(1)) {
		t.Fatalf("got added_at %v, %v, want %v", addedAt, err, at(1))
	}
	if _, ok := read.Retired("com.acme:Api"); ok || !read.Valid("com.acme:Api") {
		t.Fatal("got com.acme:Api retired or invalid after a plain reboot")
	}
}

func TestSyncVocabularyRetiresADroppedKindAndUnretiresItWhenReadded(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	full := withKinds(t, []model.KindDef{svc, api})
	syncOK(t, s, full, 1)

	read := syncOK(t, s, withKinds(t, []model.KindDef{svc}), 5)
	if got, ok := read.Retired("com.acme:Api"); !ok || !got.Equal(at(5)) {
		t.Fatalf("got Retired(com.acme:Api) = %v, %v, want %v, true", got, ok, at(5))
	}
	if !read.Valid("com.acme:Api") || !read.IsA("com.acme:Api", model.KindComponent) || read.Parent("com.acme:Api") != "com.acme:Service" {
		t.Fatal("the read registry lost the retired kind's parents")
	}
	if _, ok := read.Retired("com.acme:Service"); ok {
		t.Fatal("got com.acme:Service retired, want active")
	}

	// A second boot without it keeps the first retirement time.
	read = syncOK(t, s, withKinds(t, []model.KindDef{svc}), 9)
	if got, _ := read.Retired("com.acme:Api"); !got.Equal(at(5)) {
		t.Fatalf("got retirement time %v after a second boot, want %v", got, at(5))
	}

	read = syncOK(t, s, full, 12)
	if _, ok := read.Retired("com.acme:Api"); ok {
		t.Fatal("got com.acme:Api still retired after it was re-added")
	}
	if !retiredNull(t, s, "com.acme:Api") {
		t.Fatal("got retired_at set after re-adding, want NULL")
	}
}

func TestSyncVocabularyRefusesAChangeToAStoredKindOrPredicate(t *testing.T) {
	t.Parallel()
	many := attrP
	many.Cardinality, many.Conflict = modelv1alpha1.Cardinality_CARDINALITY_MANY, modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET
	narrowDomain := relP
	narrowDomain.Domain = []model.Kind{"com.acme:Service"}
	narrowAny := anyRel
	narrowAny.Range = []model.Kind{"com.acme:Service"}
	withIdentity := svc
	withIdentity.Identity = true
	tests := []struct {
		name          string
		first, second *model.Registry
		subject       string
	}{
		{"identity gained", withKinds(t, []model.KindDef{svc}), withKinds(t, []model.KindDef{withIdentity}), "com.acme:Service"},
		{"identity lost", withKinds(t, []model.KindDef{withIdentity}), withKinds(t, []model.KindDef{svc}), "com.acme:Service"},
		{"cardinality changed", withKinds(t, []model.KindDef{svc}, attrP), withKinds(t, []model.KindDef{svc}, many), "pager_rota"},
		{"domain narrowed", withKinds(t, []model.KindDef{svc, unit}, relP), withKinds(t, []model.KindDef{svc, unit}, narrowDomain), "routes_to"},
		{"any range narrowed", withKinds(t, []model.KindDef{svc}, anyRel), withKinds(t, []model.KindDef{svc}, narrowAny), "routes_to"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t, Config{})
			syncOK(t, s, tc.first, 1)
			_, err := s.SyncVocabulary(t.Context(), tc.second, at(2), nil, testkit.ModulesOf(tc.second)...)
			if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), tc.subject) {
				t.Fatalf("got %v, want ErrVocabularyChanged naming %s", err, tc.subject)
			}
			// The refusal rolled back: the old vocabulary still boots.
			syncOK(t, s, tc.first, 3)
		})
	}
}

func TestSyncVocabularyRefusalRollsBackKindWritesMadeBeforeIt(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	syncOK(t, s, withKinds(t, []model.KindDef{svc, unit}, attrP, relP), 1)
	many := attrP
	many.Cardinality, many.Conflict = modelv1alpha1.Cardinality_CARDINALITY_MANY, modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET
	// Adds com.acme:New and drops io.systemd:Unit (kind writes), then fails on pager_rota.
	_, err := s.SyncVocabulary(t.Context(), withKinds(t, []model.KindDef{svc, {Name: "com.acme:New", Parent: model.KindComponent}}, many, anyRel), at(2), nil, testkit.ModulesOf(withKinds(t, []model.KindDef{svc, {Name: "com.acme:New", Parent: model.KindComponent}}, many, anyRel))...)
	if !errors.Is(err, store.ErrVocabularyChanged) {
		t.Fatalf("got %v, want ErrVocabularyChanged", err)
	}
	var n int
	if err := s.db.QueryRowContext(t.Context(), `SELECT count(*) FROM term WHERE name = 'com.acme:New'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("got %d com.acme:New rows, %v, want the insert rolled back", n, err)
	}
	if !retiredNull(t, s, "io.systemd:Unit") {
		t.Fatal("got io.systemd:Unit retired, want the retirement rolled back")
	}
}

func TestSyncVocabularyAllowsWideningAndADomainKindDroppedWithItsRetirement(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	syncOK(t, s, withKinds(t, []model.KindDef{svc, unit}, relP), 1)

	// unit is dropped and leaves relP's domain with it: not a narrowing.
	narrow := relP
	narrow.Domain = []model.Kind{"com.acme:Service"}
	read := syncOK(t, s, withKinds(t, []model.KindDef{svc}, narrow), 2)
	if p, _ := read.Predicate("routes_to"); len(p.Domain) != 2 {
		t.Fatalf("got domain %v, want the stored io.systemd:Unit kept for old facts", p.Domain)
	}
	if _, ok := read.Retired("io.systemd:Unit"); !ok {
		t.Fatal("got io.systemd:Unit active, want retired")
	}

	// A wider domain (any kind) is allowed and sticks.
	read = syncOK(t, s, withKinds(t, []model.KindDef{svc, unit}, anyRel), 3)
	if p, _ := read.Predicate("routes_to"); p.Domain != nil {
		t.Fatalf("got domain %v, want any kind", p.Domain)
	}
}

func TestSyncVocabularyKeepsADroppedAdapterAttributeShapeForReads(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	syncOK(t, s, withKinds(t, nil, attrP), 1)
	read := syncOK(t, s, model.Core(), 2)
	p, ok := read.Predicate("pager_rota")
	if !ok || p.Cardinality != attrP.Cardinality || p.Type != attrP.Type || p.Conflict != attrP.Conflict {
		t.Fatalf("got %+v, %v, want the stored shape of pager_rota", p, ok)
	}
}

func TestSyncVocabularyErrorsOnAStoredShapeWithAnUnknownEnumName(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	if _, err := s.db.ExecContext(t.Context(), `INSERT INTO term (name, namespace, type, origin, value_type, cardinality, conflict, added_at) VALUES ('old_attr', 'com.dougmccall.bearing.core', 'TERM_TYPE_ATTRIBUTE', 'configured', 'NOPE', 'CARDINALITY_ONE', 'CONFLICT_POLICY_ONE', now())`); err != nil {
		t.Fatal(err)
	}
	_, err := s.SyncVocabulary(t.Context(), model.Core(), at(1), nil, testkit.ModulesOf(model.Core())...)
	if err == nil || !strings.Contains(err.Error(), "old_attr") {
		t.Fatalf("got %v, want an error naming old_attr", err)
	}
}

func TestSyncVocabularyKeepsTheTablesAcrossARestart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "bearing.duckdb")
	s, err := Open(t.Context(), Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	syncOK(t, s, withKinds(t, []model.KindDef{svc, api, unit}, attrP, relP), 1)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = newStore(t, Config{Path: path})
	many := attrP
	many.Cardinality, many.Conflict = modelv1alpha1.Cardinality_CARDINALITY_MANY, modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET
	changed := withKinds(t, []model.KindDef{svc, api, unit}, many, relP)
	if _, err := s.SyncVocabulary(t.Context(), changed, at(2), nil, testkit.ModulesOf(changed)...); !errors.Is(err, store.ErrVocabularyChanged) {
		t.Fatalf("got %v after restart, want the stored shape refused", err)
	}
	read := syncOK(t, s, withKinds(t, []model.KindDef{svc, unit}, attrP, relP), 3)
	if got, ok := read.Retired("com.acme:Api"); !ok || !got.Equal(at(3)) {
		t.Fatalf("got Retired(com.acme:Api) = %v, %v, want %v, true", got, ok, at(3))
	}
	if p, ok := read.Predicate("routes_to"); !ok || len(p.Domain) != 2 || len(p.Range) != 1 {
		t.Fatalf("got %+v, %v, want routes_to with its stored domain and range", p, ok)
	}
}

// TestSyncVocabularyRefusesACoreTermThatChangedOrWasDropped plays a core
// module that changed under a stored one: each stored row stands for what an
// older Bearing wrote, and booting today's core must fail naming the term.
func TestSyncVocabularyRefusesACoreTermThatChangedOrWasDropped(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, stored, subject string
	}{
		{"core kind dropped", `INSERT INTO term (name, namespace, type, origin, added_at) VALUES ('Widget', 'com.dougmccall.bearing.core', 'TERM_TYPE_KIND', 'core', now())`, "Widget"},
		{"core attribute dropped", `INSERT INTO term (name, namespace, type, origin, value_type, cardinality, conflict, added_at)
			VALUES ('widget_count', 'com.dougmccall.bearing.core', 'TERM_TYPE_ATTRIBUTE', 'core', 'VALUE_TYPE_FLOAT', 'CARDINALITY_ONE', 'CONFLICT_POLICY_NONE', now())`, "widget_count"},
		{"core attribute shape changed", `UPDATE term SET cardinality = 'CARDINALITY_MANY' WHERE name = 'slug'`, "slug"},
		{"core relation domain narrowed", `UPDATE term SET domain = ['Person', 'Team', 'Repository'] WHERE name = 'member_of'`, "member_of"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newStore(t, Config{})
			syncOK(t, s, nil, 1)
			if _, err := s.db.ExecContext(t.Context(), tc.stored); err != nil {
				t.Fatal(err)
			}
			_, err := s.SyncVocabulary(t.Context(), nil, at(2), nil)
			if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), tc.subject) {
				t.Fatalf("got %v, want ErrVocabularyChanged naming %s", err, tc.subject)
			}
		})
	}
}

func TestSyncVocabularyRecordsTheCoreModuleAndNamespacesEveryTerm(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	syncOK(t, s, withKinds(t, []model.KindDef{svc}, attrP), 1)
	var owner, version string
	var verified *string
	if err := s.db.QueryRowContext(t.Context(), `SELECT owner, version, verified_by FROM prefix WHERE namespace = ?`, vocab.CoreNamespace).Scan(&owner, &version, &verified); err != nil {
		t.Fatal(err)
	}
	if owner != "core" || version != vocab.Core().Version {
		t.Errorf("got prefix row %s %s, want core %s", owner, version, vocab.Core().Version)
	}
	// A test binary carries no commit, so nothing was checked.
	if want := vocab.Core().Source.Commit != ""; (verified != nil) != want || verified != nil && *verified != "build" {
		t.Errorf("got verified_by %v, want build only when the build has a commit (%q)", verified, vocab.Core().Source.Commit)
	}
	for name, want := range map[string]string{
		"com.acme:Service": "com.acme", "Component": vocab.CoreNamespace, "owned_by": vocab.CoreNamespace,
		"pager_rota": vocab.CoreNamespace, // declared bare: read as a core term until adapters publish modules
	} {
		var ns string
		if err := s.db.QueryRowContext(t.Context(), `SELECT namespace FROM term WHERE name = ?`, name).Scan(&ns); err != nil || ns != want {
			t.Errorf("term %s: got namespace %q, %v, want %q", name, ns, err, want)
		}
	}
}

func TestSyncVocabularyRefusesNarrowingACorePredicateWhileItsKindIsConfigured(t *testing.T) {
	t.Parallel()
	dep := model.Predicate{
		Name: string(model.RelDependsOn), Relation: true, Domain: []model.Kind{"com.acme:Service"},
		Cardinality: modelv1alpha1.Cardinality_CARDINALITY_MANY, Conflict: modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE,
	}
	s := newStore(t, Config{})
	syncOK(t, s, withKinds(t, []model.KindDef{{Name: "com.acme:Service"}}, dep), 1)
	_, err := s.SyncVocabulary(t.Context(), withKinds(t, []model.KindDef{{Name: "com.acme:Service"}}), at(2), nil, testkit.ModulesOf(withKinds(t, []model.KindDef{{Name: "com.acme:Service"}}))...)
	if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "depends_on") || !strings.Contains(err.Error(), "com.acme:Service") {
		t.Fatalf("got %v, want ErrVocabularyChanged naming depends_on and com.acme:Service", err)
	}
	syncOK(t, s, nil, 3)
}

func TestSyncVocabularyRecordsAnOperatorModuleWithItsSourceAndTheChecksThatPassed(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	reg := withKinds(t, []model.KindDef{svc})
	mod := vocab.Module{Namespace: "com.acme", Version: "1.2.0", Source: vocab.Source{
		Repo: "https://github.com/acme/vocab", Path: "k8s.yaml", Commit: strings.Repeat("a", 40), SHA256: strings.Repeat("b", 64), VerifiedBy: "commit+sha256",
	}}
	if _, err := s.SyncVocabulary(t.Context(), reg, at(1), nil, mod); err != nil {
		t.Fatal(err)
	}
	var owner, version, repo, path, commit, sum, verified string
	if err := s.db.QueryRowContext(t.Context(), `SELECT owner, version, repo, path, commit_sha, sha256, verified_by FROM prefix WHERE namespace = 'com.acme'`).
		Scan(&owner, &version, &repo, &path, &commit, &sum, &verified); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join([]string{owner, version, repo, path, commit, sum, verified}, " "); got != "operator 1.2.0 "+mod.Source.Repo+" k8s.yaml "+mod.Source.Commit+" "+mod.Source.SHA256+" commit+sha256" {
		t.Errorf("prefix row = %q", got)
	}
	// A later version replaces the row.
	mod.Version, mod.Source.VerifiedBy = "1.3.0", "sha256"
	if _, err := s.SyncVocabulary(t.Context(), reg, at(2), nil, mod); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(t.Context(), `SELECT version, verified_by FROM prefix WHERE namespace = 'com.acme'`).Scan(&version, &verified); err != nil || version != "1.3.0" || verified != "sha256" {
		t.Errorf("after a new version: %q %q, %v", version, verified, err)
	}
}

func TestSyncVocabularyRefusesATermWhoseNamespaceHasNoModule(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	_, err := s.SyncVocabulary(t.Context(), withKinds(t, []model.KindDef{svc}), at(1), nil)
	if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "com.acme:Service") || !strings.Contains(err.Error(), "no module") {
		t.Fatalf("got %v, want a refusal naming com.acme:Service and its missing module", err)
	}
	// Nothing was written: the refusal rolled the transaction back.
	var n int
	if err := s.db.QueryRowContext(t.Context(), `SELECT count(*) FROM term WHERE name = 'com.acme:Service'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows after the refusal: %d, %v, want 0", n, err)
	}
}

func TestSyncVocabularyRefusesANamespaceAnotherOwnerHolds(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	reg := withKinds(t, []model.KindDef{svc})
	mod := vocab.Module{Namespace: "com.acme", Version: "1"}
	if _, err := s.SyncVocabulary(t.Context(), reg, at(1), nil, mod); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(t.Context(), `UPDATE prefix SET owner = 'adapter' WHERE namespace = 'com.acme'`); err != nil {
		t.Fatal(err)
	}
	_, err := s.SyncVocabulary(t.Context(), reg, at(2), nil, mod)
	if !errors.Is(err, store.ErrVocabularyChanged) || !strings.Contains(err.Error(), "com.acme") || !strings.Contains(err.Error(), "adapter module") {
		t.Fatalf("got %v, want a refusal: the namespace belongs to an adapter's module", err)
	}
}

// A term keeps the commit it was first stored under: the module moving on, or
// dropping the kind, does not rewrite where it came from.
func TestSyncVocabularyKeepsATermsProvenanceWhenTheModuleMovesOn(t *testing.T) {
	t.Parallel()
	s := newStore(t, Config{})
	mod := func(version, commit string) vocab.Module {
		return vocab.Module{Namespace: "com.acme", Version: version, Source: vocab.Source{
			Repo: "https://github.com/acme/vocab", Path: "k8s.yaml", Commit: strings.Repeat(commit, 40), SHA256: strings.Repeat(commit, 64), VerifiedBy: "commit",
		}}
	}
	if _, err := s.SyncVocabulary(t.Context(), withKinds(t, []model.KindDef{svc}, attrP), at(1), nil, mod("1.0.0", "a")); err != nil {
		t.Fatal(err)
	}
	// Commit B no longer has the kind.
	if _, err := s.SyncVocabulary(t.Context(), model.Core(), at(2), nil, mod("2.0.0", "b")); err != nil {
		t.Fatal(err)
	}
	var version, commit, sum, verified string
	if err := s.db.QueryRowContext(t.Context(), `SELECT module_version, commit_sha, sha256, verified_by FROM term WHERE name = 'com.acme:Service'`).Scan(&version, &commit, &sum, &verified); err != nil {
		t.Fatal(err)
	}
	if version != "1.0.0" || commit != strings.Repeat("a", 40) || sum != strings.Repeat("a", 64) || verified != "commit" {
		t.Errorf("retired kind names %s %s %s %s, want commit a's", version, commit, sum, verified)
	}
	// Bringing it back under commit B still names A: set on insert only.
	if _, err := s.SyncVocabulary(t.Context(), withKinds(t, []model.KindDef{svc}), at(3), nil, mod("2.0.0", "b")); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRowContext(t.Context(), `SELECT commit_sha FROM term WHERE name = 'com.acme:Service'`).Scan(&commit); err != nil || commit != strings.Repeat("a", 40) {
		t.Errorf("after return: commit %q, %v, want a's", commit, err)
	}
	// The prefix row names the module as last loaded.
	if err := s.db.QueryRowContext(t.Context(), `SELECT commit_sha FROM prefix WHERE namespace = 'com.acme'`).Scan(&commit); err != nil || commit != strings.Repeat("b", 40) {
		t.Errorf("prefix commit %q, %v, want b's", commit, err)
	}
}
