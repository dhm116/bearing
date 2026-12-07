package boot

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"bearing.example/pkg/clock"
	"bearing.example/pkg/vocab"
)

// noGit is a git that cannot reach anything, so a boot test verifies the
// operator module against its checksum and never touches a real remote.
func noGit(context.Context, string, []string, ...string) ([]byte, error) {
	return nil, errors.New("git is not available in this test")
}

// operatorCommit is the commit the tests pin; no repository has it.
const operatorCommit = "0123456789abcdef0123456789abcdef01234567"

// useOperator writes yaml beside the world's settings and pins it by checksum.
func (w *world) useOperator(t *testing.T, yaml string) {
	t.Helper()
	file := filepath.Join(w.dir, "operator.yaml")
	if err := os.WriteFile(file, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(yaml))
	w.settings.Vocabulary.OperatorModule = &OperatorModuleSettings{
		Repo: "https://github.com/acme/vocab", Path: "acme.yaml", Commit: operatorCommit, SHA256: hex.EncodeToString(sum[:]), File: file,
	}
}

// boot is the Env a boot test starts with: the world's variables, no git, and
// clk for time (nil: the real clock).
func (w *world) boot(clk clock.Clock) Env {
	return Env{Getenv: w.getenv, Clock: clk, Operator: vocab.OperatorLoader{Git: noGit}}
}

// dbRows runs query against the store file a test booted and returns its rows.
func dbRows(t *testing.T, file, query string) [][]any {
	t.Helper()
	db, err := sql.Open("duckdb", file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	cols, _ := rows.Columns()
	var out [][]any
	for rows.Next() {
		row := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range row {
			ptrs[i] = &row[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	return out
}

func TestAssembleRecordsWhereEveryOperatorTermCameFromAndThePassedCheck(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "bearing.duckdb")
	w := newWorld(t, func(s *Settings) { s.Store.URL = "duckdb://" + file })
	w.useOperator(t, k8sService)
	writeDecl(t, w, svcDecl(true))
	r, err := Assemble(t.Context(), w.settings, w.boot(nil))
	if err != nil {
		t.Fatal(err)
	}
	r.Close()

	om := w.settings.Vocabulary.OperatorModule
	rows := dbRows(t, file, `SELECT t.name, p.owner, p.repo, p.path, p.commit_sha, p.sha256, p.verified_by
		FROM term t JOIN prefix p ON p.namespace = t.namespace WHERE t.namespace = 'io.k8s' ORDER BY t.name`)
	var got []string
	for _, row := range rows {
		got = append(got, fmt.Sprint(row...))
	}
	var want []string
	for _, name := range []string{"io.k8s:Service", "io.k8s:cluster_ip", "io.k8s:exposes"} {
		want = append(want, fmt.Sprint(name, "operator", om.Repo, om.Path, om.Commit, om.SHA256, "sha256"))
	}
	if !slices.Equal(got, want) {
		t.Errorf("term rows with their module:\n got %q\nwant %q", got, want)
	}
	// Every namespace a term uses has a prefix row, and the operator's terms
	// are not in the core's namespace.
	if rows := dbRows(t, file, `SELECT t.name FROM term t LEFT JOIN prefix p ON p.namespace = t.namespace WHERE p.namespace IS NULL`); len(rows) != 0 {
		t.Errorf("terms with no prefix row: %v", rows)
	}
	if rows := dbRows(t, file, `SELECT name FROM term WHERE namespace = 'io.k8s' AND origin <> 'configured'`); len(rows) != 0 {
		t.Errorf("operator terms not marked configured: %v", rows)
	}
	// Nothing the operator module defines is in the core's namespace. What an
	// adapter's declaration adds is still bare until stream A moves it to the
	// adapter's own namespace.
	rows = dbRows(t, file, `SELECT name FROM term WHERE origin = 'configured' AND namespace = 'com.dougmccall.bearing.core' ORDER BY name`)
	if len(rows) != 1 || rows[0][0] != "codeowners_rules" {
		t.Errorf("configured rows in the core namespace: %v, want only the github declaration's codeowners_rules", rows)
	}
}

func TestAssembleStopsWhenOneByteOfTheOperatorModuleChanges(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	w.useOperator(t, k8sService)
	file := w.settings.Vocabulary.OperatorModule.File
	if err := os.WriteFile(file, []byte(strings.Replace(k8sService, "1.0.0", "1.0.1", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Assemble(t.Context(), w.settings, w.boot(nil))
	if err == nil || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("got %v, want a stop naming the file and its sha256", err)
	}
}

func TestAssembleStopsWhenNoCheckOfTheOperatorModuleCanRun(t *testing.T) {
	t.Parallel()
	w := newWorld(t, nil)
	w.useOperator(t, k8sService)
	w.settings.Vocabulary.OperatorModule.SHA256 = ""
	_, err := Assemble(t.Context(), w.settings, w.boot(nil))
	if err == nil || !strings.Contains(err.Error(), "no check could run") {
		t.Fatalf("got %v, want a stop: git cannot reach the repository and no checksum is pinned", err)
	}
}

func TestAssembleRefusesAMovingRefForTheOperatorModule(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"main", "v1", operatorCommit[:8]} {
		w := newWorld(t, nil)
		w.useOperator(t, k8sService)
		w.settings.Vocabulary.OperatorModule.Commit = ref
		if _, err := Assemble(t.Context(), w.settings, w.boot(nil)); err == nil || !strings.Contains(err.Error(), "full lower-case commit SHA") {
			t.Errorf("commit %q: got %v, want a refusal", ref, err)
		}
	}
}

func TestAPinnedNamespaceIsLoadedForItsNamedAdapter(t *testing.T) {
	t.Parallel()
	s := &Settings{Adapters: []AdapterSettings{{Name: "kube"}, {Name: "other"}}}
	s.Vocabulary.Namespaces = []NamespacePin{{Namespace: "io.k8s", Adapter: "kube"}}
	pins, err := s.pins()
	if err != nil {
		t.Fatal(err)
	}
	if !pins.Allows("io.k8s", "kube") || pins.Allows("io.k8s", "other") {
		t.Errorf("pins %v: want io.k8s open to kube alone", pins)
	}
	// The pinned namespace is loaded, so config may already name its terms.
	names, err := s.names()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := names.Resolve("k8s:Service"); err != nil || got != "io.k8s:Service" {
		t.Errorf("k8s:Service resolved to %q, %v, want io.k8s:Service", got, err)
	}
	// The operator module's own namespace cannot be pinned to an adapter.
	s.Vocabulary.Namespaces = []NamespacePin{{Namespace: "io.k8s", Adapter: "kube"}}
	if _, err := registryOf(s, k8sService); err == nil || !strings.Contains(err.Error(), "operator module's namespace") {
		t.Errorf("got %v, want the pin of the operator's namespace refused", err)
	}
}

func TestAliasesGiveNewNamesItsCallerAndWinOverALastSegment(t *testing.T) {
	t.Parallel()
	s := &Settings{Adapters: []AdapterSettings{{Name: "kube"}}}
	s.Vocabulary.Namespaces = []NamespacePin{{Namespace: "com.example.k8s", Adapter: "kube"}}
	s.Vocabulary.Aliases = map[string]string{"k8s": "io.k8s"}
	yaml := strings.Replace(k8sService, "extends: Component", "extends: k8s:Service", 1)
	// Without the alias two namespaces end in k8s, and k8s:Service is ambiguous.
	plain := &Settings{Adapters: s.Adapters, Vocabulary: VocabularySettings{Namespaces: s.Vocabulary.Namespaces}}
	if _, err := registryOf(plain, strings.Replace(k8sService, "extends: Component", "extends: k8s:Missing", 1)); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("without the alias got %v, want an ambiguous short name", err)
	}
	// With it, k8s means io.k8s: the kind below extends itself, so Extend names it.
	if _, err := registryOf(s, yaml); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Errorf("with the alias got %v, want k8s:Service read as io.k8s:Service (a cycle)", err)
	}
}

func TestHalfLifeKeysResolveThroughNames(t *testing.T) {
	t.Parallel()
	s := &Settings{Matching: MatchingSettings{HalfLife: map[string]string{"k8s:Service": "P30D", "Team": "P90D", "svc:Service": "P30D"}}}
	s.Vocabulary.Aliases = map[string]string{"svc": "io.k8s"}
	reg, err := registryOf(s, k8sService)
	if err != nil {
		t.Fatal(err)
	}
	names, err := s.names(loadedNamespaces(reg)...)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := s.Matching.config(reg, names)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HalfLifeOf("io.k8s:Service") != 30*24*time.Hour || cfg.HalfLifeOf("Team") != 90*24*time.Hour {
		t.Errorf("half-lives got %v, want the short and aliased keys stored under io.k8s:Service", cfg.HalfLife)
	}
	s.Matching.HalfLife = map[string]string{"vault:Policy": "P1D"}
	if _, err := s.Matching.config(reg, names); err == nil || !strings.Contains(err.Error(), "unknown namespace") {
		t.Errorf("got %v, want a key in an unknown namespace refused", err)
	}
	s.Matching.HalfLife = map[string]string{"k8s:Nothing": "P1D"}
	if _, err := s.Matching.config(reg, names); err == nil || !strings.Contains(err.Error(), "is not a kind") {
		t.Errorf("got %v, want an unknown kind refused", err)
	}
}
