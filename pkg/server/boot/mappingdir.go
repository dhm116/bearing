package boot

import (
	"fmt"
	"os"
	"path/filepath"
)

// adapterMappingFiles are the three files an adapter reads from its adapter
// directory (ADR 14). Write access to any of them decides what leaves a
// system, so each gets the settings file's check (C-OPS-3).
var adapterMappingFiles = []string{"adapter_mapping.yaml", "spec.lock", "spec.json"}

// checkMappingDir refuses an adapter directory, or one of its three runtime
// files, that is not the right kind of file, that anyone but the service user
// or root owns (owner says who), or that its group or others can write. Each
// is opened, and the check runs on the open descriptor, after symlinks are
// resolved. It is a check at start: the adapter reopens the files by path
// later, so a directory above this one, and the directory a symlinked file's
// target lives in, must be writable only by the service user or root, which
// is not checked (docs/edge-cases.md). It returns the directory with symlinks
// resolved, which is what the adapter is given. Every error names the path it
// is about.
func checkMappingDir(dir string, owner func(os.FileInfo) error) (string, error) {
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fmt.Errorf("%s: %w", dir, unwrapPathError(err))
	}
	if err := checkOpened(resolved, true, owner); err != nil {
		return "", err
	}
	for _, name := range adapterMappingFiles {
		if err := checkOpened(filepath.Join(resolved, name), false, owner); err != nil {
			return "", err
		}
	}
	return resolved, nil
}

// checkOpened opens path and checks what it opened.
func checkOpened(path string, wantDir bool, owner func(os.FileInfo) error) error {
	f, err := os.Open(path) //nolint:gosec // G304: the operator names the directory; the check is the point
	if err != nil {
		return fmt.Errorf("%s: %w", path, unwrapPathError(err))
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", path, unwrapPathError(err))
	case wantDir && !fi.IsDir():
		return fmt.Errorf("%s: is not a directory: adapter_mapping names the adapter's directory, not a file", path)
	case !wantDir && !fi.Mode().IsRegular():
		return fmt.Errorf("%s: is not a regular file", path)
	case fi.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("%s: must not be writable by its group or by others (mode %04o)", path, fi.Mode().Perm())
	}
	if err := owner(fi); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// unwrapPathError drops the path an *os.PathError repeats, so the caller's
// prefix names it once.
func unwrapPathError(err error) error {
	if pe, ok := err.(*os.PathError); ok { //nolint:errorlint // only the outermost error carries the repeated path
		return pe.Err
	}
	return err
}
