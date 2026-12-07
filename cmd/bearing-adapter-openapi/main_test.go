package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bearing.example/pkg/adapter"
	"bearing.example/pkg/model"
)

func TestOpenNamesTheVariableOrThePathWhenTheDirectoryIsNotUsable(t *testing.T) {
	t.Parallel()
	if _, err := open(func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), adapter.EnvMappingDir) {
		t.Errorf("open with no variable = %v, want an error naming %s", err, adapter.EnvMappingDir)
	}
	missing := filepath.Join(t.TempDir(), "nope")
	if _, err := open(func(string) string { return missing }); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("open(missing dir) = %v, want an error naming %s", err, missing)
	}
	empty := t.TempDir()
	_, err := open(func(string) string { return empty })
	if want := filepath.Join(empty, "adapter_mapping.yaml"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("open(empty dir) = %v, want an error naming %s", err, want)
	}
	if _, err := os.Stat(empty); err != nil {
		t.Fatal(err)
	}
}

func TestRunWithNoDirectoryServesDescribeAloneAndSaysItTakesAnAdapterMapping(t *testing.T) {
	t.Parallel()
	var d adapter.DescribeResult
	var syncErr error
	serve := func(_, _ string, a adapter.Adapter) int {
		var err error
		if d, err = a.Describe(t.Context()); err != nil {
			t.Error(err)
		}
		_, syncErr = a.Sync(t.Context(), adapter.SyncParams{})
		if _, err := a.Handle(t.Context(), adapter.HandleParams{}); err == nil {
			t.Error("Handle succeeded with no adapter directory")
		}
		return 0
	}
	if code := run(func(string) string { return "" }, io.Discard, serve); code != 0 {
		t.Fatalf("run = %d, want it to serve", code)
	}
	if !d.TakesAdapterMapping || syncErr == nil {
		t.Errorf("Describe takes_adapter_mapping = %v, Sync error %v; want true and a refusal", d.TakesAdapterMapping, syncErr)
	}
}

func TestRunReportsAnUnusableDirectoryAndExitsNonZeroWithoutServing(t *testing.T) {
	t.Parallel()
	var stderr strings.Builder
	served := false
	serve := func(string, string, adapter.Adapter) int { served = true; return 0 }
	missing := filepath.Join(t.TempDir(), "nope")
	if code := run(func(string) string { return missing }, &stderr, serve); code != 1 || served || !strings.Contains(stderr.String(), missing) {
		t.Errorf("run = %d (served %v), stderr %q; want 1, not served, and the path named", code, served, stderr.String())
	}
}

func TestRunServesTheAdapterTheDirectoryDescribes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	spec := `{"openapi":"3.0.0"}`
	sum := sha256.Sum256([]byte(spec))
	mapping := "apiVersion: bearing/v1alpha1\nkind: AdapterMapping\nmetadata: {name: t}\nspec:\n  namespace: io.test.cmd\n  version: 0.1.0\n  key_namespace: t\n" +
		"  kinds:\n    - name: Thing\n      routes: [{path: /things}]\n      key: {key_type: thing, parts: [{field: id}]}\n"
	for name, body := range map[string]string{"adapter_mapping.yaml": mapping, "spec.json": spec, "spec.lock": "source: x\nsha256: " + hex.EncodeToString(sum[:]) + "\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var gotName string
	var emits []model.Kind
	serve := func(name, _ string, a adapter.Adapter) int {
		gotName = name
		d, err := a.Describe(t.Context())
		if err != nil {
			t.Error(err)
		}
		emits = d.Emits
		return 7
	}
	if code := run(func(string) string { return dir }, io.Discard, serve); code != 7 || gotName != "bearing-adapter-openapi" || len(emits) != 1 || emits[0] != "io.test.cmd:Thing" {
		t.Errorf("run = %d, name %q, emits %v; want the serve code, the binary's name and the mapping's kind", code, gotName, emits)
	}
}
