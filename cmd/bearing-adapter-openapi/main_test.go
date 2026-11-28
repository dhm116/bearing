package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenNamesTheVariableOrThePathWhenTheDirectoryIsNotUsable(t *testing.T) {
	t.Parallel()
	if _, err := open(func(string) string { return "" }); err == nil || !strings.Contains(err.Error(), EnvMappingDir) {
		t.Errorf("open with no variable = %v, want an error naming %s", err, EnvMappingDir)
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
