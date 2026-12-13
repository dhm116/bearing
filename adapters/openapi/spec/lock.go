// Package spec reads an adapter directory's three runtime files (ADR 14) and
// checks the spec against its lock. The generic adapter calls it at start; it
// never runs or compiles anything from the directory.
package spec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The runtime files of an adapter directory.
const (
	MappingFile = "adapter_mapping.yaml"
	LockFile    = "spec.lock"
	SpecFile    = "spec.json"
)

// Size limits, so a hostile or mistaken directory cannot exhaust memory.
const (
	MaxMappingBytes = 1 << 20
	MaxLockBytes    = 4 << 10
	MaxSpecBytes    = 64 << 20
)

// Files are the bytes of the three runtime files. Dir names where they came
// from, for errors; it is empty for files embedded in a binary.
type Files struct {
	Dir     string
	Mapping []byte
	Lock    []byte
	Spec    []byte
}

// Lock is spec.lock: where the spec came from and the sha256 of the copy that
// was read, in hex. A trimmed copy is allowed, so the sum covers spec.json
// as committed.
type Lock struct {
	Source string `yaml:"source"`
	SHA256 string `yaml:"sha256"`
}

// ReadDir reads the three runtime files of dir. A missing or unreadable
// directory or file, a file over its size limit or one that is not a regular
// file is an error naming its path.
func ReadDir(dir string) (Files, error) {
	fi, err := os.Stat(dir)
	if err != nil {
		return Files{}, fmt.Errorf("spec: adapter directory %s: %w", dir, unwrapPath(err))
	}
	if !fi.IsDir() {
		return Files{}, fmt.Errorf("spec: adapter directory %s: not a directory", dir)
	}
	f := Files{Dir: dir}
	for _, r := range []struct {
		name string
		max  int64
		into *[]byte
	}{
		{MappingFile, MaxMappingBytes, &f.Mapping},
		{LockFile, MaxLockBytes, &f.Lock},
		{SpecFile, MaxSpecBytes, &f.Spec},
	} {
		if *r.into, err = ReadRegular(filepath.Join(dir, r.name), r.max); err != nil {
			return Files{}, err
		}
	}
	return f, nil
}

// ReadRegular reads a regular file of at most limit bytes.
func ReadRegular(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // the operator names the directory
	if err != nil {
		return nil, fmt.Errorf("spec: %s: %w", path, unwrapPath(err))
	}
	defer func() { _ = f.Close() }() // only read
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("spec: %s: %w", path, unwrapPath(err))
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("spec: %s: not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("spec: %s: %w", path, unwrapPath(err))
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("spec: %s: larger than %d bytes", path, limit)
	}
	return b, nil
}

// unwrapPath drops the path from an *fs.PathError, since callers name it.
func unwrapPath(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// ParseLock decodes spec.lock, which holds exactly source and sha256.
func ParseLock(data []byte) (Lock, error) {
	var l Lock
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&l); err != nil {
		return Lock{}, fmt.Errorf("decode: %w", err)
	}
	l.SHA256 = strings.ToLower(l.SHA256)
	if l.Source == "" {
		return Lock{}, errors.New("source is empty")
	}
	if b, err := hex.DecodeString(l.SHA256); err != nil || len(b) != sha256.Size {
		return Lock{}, errors.New("sha256 is not 64 hex digits")
	}
	return l, nil
}

// Verify checks that spec.json hashes to the sum in spec.lock and returns
// the lock. A mismatch names both sums and both files.
func (f Files) Verify() (Lock, error) {
	lockPath, specPath := f.path(LockFile), f.path(SpecFile)
	l, err := ParseLock(f.Lock)
	if err != nil {
		return Lock{}, fmt.Errorf("spec: %s: %w", lockPath, err)
	}
	sum := sha256.Sum256(f.Spec)
	if got := hex.EncodeToString(sum[:]); got != l.SHA256 {
		return Lock{}, fmt.Errorf("spec: %s has sha256 %s, but %s says %s", specPath, got, lockPath, l.SHA256)
	}
	return l, nil
}

func (f Files) path(name string) string {
	if f.Dir == "" {
		return name
	}
	return filepath.Join(f.Dir, name)
}
