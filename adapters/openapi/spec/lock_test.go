package spec_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bearing.example/adapters/openapi/spec"
)

const specJSON = `{"openapi":"3.1.0"}`

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func writeDir(t *testing.T, lock string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		spec.MappingFile: "kind: AdapterMapping\n",
		spec.LockFile:    lock,
		spec.SpecFile:    specJSON,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestVerifyAcceptsASpecThatMatchesItsLock(t *testing.T) {
	t.Parallel()
	dir := writeDir(t, "source: https://example.test/spec.json\nsha256: "+sum(specJSON)+"\n")
	f, err := spec.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	l, err := f.Verify()
	if err != nil || l.Source != "https://example.test/spec.json" {
		t.Fatalf("Verify = %+v, %v; want the lock and no error", l, err)
	}
}

func TestVerifyRefusesASpecThatDoesNotMatchItsLockNamingBothSums(t *testing.T) {
	t.Parallel()
	stale := sum("something else")
	dir := writeDir(t, "source: x\nsha256: "+stale+"\n")
	f, err := spec.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Verify()
	if err == nil {
		t.Fatal("Verify accepted a spec whose sha256 differs from spec.lock")
	}
	for _, want := range []string{filepath.Join(dir, spec.SpecFile), filepath.Join(dir, spec.LockFile), sum(specJSON), stale} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
}

func TestParseLockRefusesWhatIsNotALock(t *testing.T) {
	t.Parallel()
	for name, in := range map[string]string{
		"unknown field": "source: x\nsha256: " + sum("a") + "\nextra: 1\n",
		"short sum":     "source: x\nsha256: abcd\n",
		"no source":     "sha256: " + sum("a") + "\n",
		"not yaml":      "{{{",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := spec.ParseLock([]byte(in)); err == nil {
				t.Errorf("ParseLock(%q) = nil error, want one", in)
			}
		})
	}
}

func TestReadDirNamesTheMissingPath(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "nope")
	if _, err := spec.ReadDir(missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("ReadDir(missing dir) error = %v, want one naming %s", err, missing)
	}
	dir := writeDir(t, "source: x\nsha256: "+sum(specJSON)+"\n")
	if err := os.Remove(filepath.Join(dir, spec.SpecFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := spec.ReadDir(dir); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, spec.SpecFile)) {
		t.Fatalf("ReadDir(no spec.json) error = %v, want one naming spec.json's path", err)
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := spec.ReadDir(file); err == nil || !strings.Contains(err.Error(), file) {
		t.Fatalf("ReadDir(a file) error = %v, want one naming %s", err, file)
	}
}

func TestReadDirRefusesAnOversizeFile(t *testing.T) {
	t.Parallel()
	dir := writeDir(t, "source: x\nsha256: "+sum(specJSON)+"\n")
	big := make([]byte, spec.MaxLockBytes+1)
	if err := os.WriteFile(filepath.Join(dir, spec.LockFile), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := spec.ReadDir(dir); err == nil {
		t.Fatal("ReadDir accepted a spec.lock over its size limit")
	}
}

func TestReadDirRefusesAFileThatIsNotRegular(t *testing.T) {
	t.Parallel()
	dir := writeDir(t, "source: x\nsha256: "+sum(specJSON)+"\n")
	path := filepath.Join(dir, spec.SpecFile)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := spec.ReadDir(dir); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("ReadDir with a directory for spec.json = %v, want one naming %s", err, path)
	}
}

func TestVerifyNamesTheLockFileWhenItIsMalformedAndEmbeddedFilesByNameAlone(t *testing.T) {
	t.Parallel()
	f := spec.Files{Lock: []byte("sha256: zz\nsource: x\n"), Spec: []byte(specJSON)}
	if _, err := f.Verify(); err == nil || !strings.Contains(err.Error(), "spec.lock") || strings.Contains(err.Error(), "/") {
		t.Errorf("Verify = %v, want spec.lock named with no directory", err)
	}
	f.Lock = []byte("source: x\nsha256: " + sum("other") + "\n")
	if _, err := f.Verify(); err == nil || !strings.Contains(err.Error(), "spec.json has sha256") {
		t.Errorf("Verify = %v, want spec.json named alone", err)
	}
}
