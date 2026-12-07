package openapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bearing.example/adapters/openapi/spec"
)

func TestOpenFailsNamingThePathForAMissingOrUnreadableDirectory(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "no-such-adapter")
	if _, err := Open(missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("Open(missing) error = %v, want one naming %s", err, missing)
	}
	dir := fixtureDir(t, "k8s")
	for _, name := range []string{spec.MappingFile, spec.LockFile, spec.SpecFile} {
		path := filepath.Join(dir, name)
		b, err := os.ReadFile(path) //nolint:gosec // a temp file of the test
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("Open without %s error = %v, want one naming %s", name, err, path)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil { //nolint:gosec // a temp file of the test
			t.Fatal(err)
		}
	}
	if _, err := Open(dir); err != nil {
		t.Errorf("Open(restored) = %v, want none", err)
	}
}

func TestOpenRefusesASpecThatDoesNotMatchItsLockNamingBothSums(t *testing.T) {
	t.Parallel()
	dir := fixtureDir(t, "k8s")
	specPath := filepath.Join(dir, spec.SpecFile)
	b, err := os.ReadFile(specPath) //nolint:gosec // a temp file of the test
	if err != nil {
		t.Fatal(err)
	}
	locked := sha(b)
	edited := append([]byte(" "), b...)                           // one byte, and the adapter must stop
	if err := os.WriteFile(specPath, edited, 0o600); err != nil { //nolint:gosec // a temp file of the test
		t.Fatal(err)
	}
	_, err = Open(dir)
	if err == nil {
		t.Fatal("Open accepted a spec.json that does not match spec.lock")
	}
	for _, want := range []string{specPath, filepath.Join(dir, spec.LockFile), locked, sha(edited)} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestOpenNamesTheMappingFileWhenItIsWrong(t *testing.T) {
	t.Parallel()
	dir := adapterDir(t, "spec:\n  colour: red\n", "{}")
	if _, err := Open(dir); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, spec.MappingFile)+":2:") {
		t.Errorf("Open error = %v, want the mapping's path and line", err)
	}
}

func TestDescribeSaysTheAdapterTakesAnAdapterMappingOnlyWhenTheServerNamedTheDirectory(t *testing.T) {
	t.Parallel()
	dir := fixtureDir(t, "k8s")
	opened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := opened.Describe(t.Context()); err != nil || !d.TakesAdapterMapping {
		t.Errorf("Open: Describe = %+v, %v, want takes_adapter_mapping", d, err)
	}
	// An adapter built from embedded files comes with its own binary: ADR 14
	// has it declare that it takes none.
	f, err := spec.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := New(f)
	if err != nil {
		t.Fatal(err)
	}
	if d, err := embedded.Describe(t.Context()); err != nil || d.TakesAdapterMapping {
		t.Errorf("New: Describe = %+v, %v, want takes_adapter_mapping unset", d, err)
	}
}
