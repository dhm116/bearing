package boot

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bearing.example/pkg/adapter"
)

// writeAdapterDir writes the three runtime files of an adapter directory.
func writeAdapterDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range adapterMappingFiles {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func realPath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func okOwner(os.FileInfo) error { return nil }

func TestAdapterMappingResolvesAgainstTheSettingsFilesDirectoryAndIsCleaned(t *testing.T) {
	t.Parallel()
	s := &Settings{dir: "/etc/bearing"}
	for in, want := range map[string]string{
		"adapters/k8s":          "/etc/bearing/adapters/k8s",
		"./adapters/../k8s/":    "/etc/bearing/k8s",
		"/srv/adapters/./k8s//": "/srv/adapters/k8s",
		"../shared/k8s":         "/etc/shared/k8s",
	} {
		if got, err := s.resolvePath(in); err != nil || got != want {
			t.Errorf("resolvePath(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	// Load records the settings file's directory.
	dir := t.TempDir()
	file := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(file, []byte(goodSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := loaded.resolvePath("k8s"); err != nil || got != filepath.Join(realPathOrSame(dir), "k8s") && got != filepath.Join(dir, "k8s") {
		t.Errorf("after Load, k8s resolved to %q, %v, want it under %s", got, err, dir)
	}
	// Settings from Parse have no file to resolve against.
	if _, err := (&Settings{}).resolvePath("k8s"); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("a relative path with no settings file: got %v, want a refusal", err)
	}
}

func realPathOrSame(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func TestAdapterMappingRefusesAURLAndAnAdapterAtAnAddress(t *testing.T) {
	t.Parallel()
	s := &Settings{dir: "/etc/bearing"}
	for _, u := range []string{"https://example.com/k8s", "file:///etc/k8s", "git+ssh://host/k8s", "s3://bucket/k8s", ""} {
		if _, err := s.mappingDir(u, &AdapterSettings{Command: "/bin/x"}); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
	if _, err := s.mappingDir("/srv/k8s", &AdapterSettings{Address: "https://adapter.example:9443"}); err == nil || !strings.Contains(err.Error(), "at an address") {
		t.Errorf("an adapter at an address: got %v, want a refusal", err)
	}
}

func TestCheckMappingDirRefusesADirectoryOrFileOthersCouldWriteNamingThePath(t *testing.T) {
	t.Parallel()
	for _, target := range append([]string{"."}, adapterMappingFiles...) {
		modes := []os.FileMode{0o666, 0o662, 0o626}
		if target == "." {
			modes = []os.FileMode{0o777, 0o772, 0o727} // the owner keeps x, so cleanup works
		}
		for _, mode := range modes {
			t.Run(target+"/"+mode.String(), func(t *testing.T) {
				t.Parallel()
				dir := writeAdapterDir(t)
				path := filepath.Join(dir, target)
				if err := os.Chmod(path, mode); err != nil {
					t.Fatal(err)
				}
				_, err := checkMappingDir(dir, okOwner)
				if err == nil || !strings.Contains(err.Error(), realPath(t, path)) || !strings.Contains(err.Error(), "writable by its group or by others") {
					t.Fatalf("mode %v: got %v, want a refusal naming %s", mode, err, path)
				}
			})
		}
	}
	// Group or others may read, and the owner may write.
	dir := writeAdapterDir(t)
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // G302: a readable directory
		t.Fatal(err)
	}
	for _, name := range adapterMappingFiles {
		if err := os.Chmod(filepath.Join(dir, name), 0o644); err != nil { //nolint:gosec // G302: readable files
			t.Fatal(err)
		}
	}
	if got, err := checkMappingDir(dir, okOwner); err != nil || got != realPath(t, dir) {
		t.Errorf("a directory only its owner writes: got %q, %v, want %q", got, err, realPath(t, dir))
	}
}

// The owner check runs on the directory and on each file, with the file's own
// information. It is injected, so a test needs no other user or root.
func TestCheckMappingDirRefusesADirectoryOrFileAnotherUserOwns(t *testing.T) {
	t.Parallel()
	foreign := func(name string) func(os.FileInfo) error {
		return func(fi os.FileInfo) error {
			if fi.Name() == name {
				return errors.New("must be owned by the service user or root, not uid 12345")
			}
			return nil
		}
	}
	dir := writeAdapterDir(t)
	for _, target := range append([]string{filepath.Base(realPath(t, dir))}, adapterMappingFiles...) {
		_, err := checkMappingDir(dir, foreign(target))
		path := realPath(t, dir)
		if target != filepath.Base(path) {
			path = filepath.Join(path, target)
		}
		if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "uid 12345") {
			t.Errorf("owner of %s: got %v, want a refusal naming %s", target, err, path)
		}
	}
	// This process's own check accepts what this user owns, and refuses a file
	// whose system data it cannot read.
	if _, err := checkMappingDir(dir, checkOwner); err != nil {
		t.Errorf("files this user owns: %v", err)
	}
}

func TestCheckMappingDirChecksWhatASymlinkPointsAt(t *testing.T) {
	t.Parallel()
	dir := writeAdapterDir(t)
	elsewhere := t.TempDir()
	target := filepath.Join(elsewhere, "spec.json")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "spec.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "spec.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := checkMappingDir(dir, okOwner); err != nil {
		t.Fatalf("a link to a file only its owner writes: %v", err)
	}
	if err := os.Chmod(target, 0o666); err != nil { //nolint:gosec // G302: the test makes it unsafe
		t.Fatal(err)
	}
	if _, err := checkMappingDir(dir, okOwner); err == nil || !strings.Contains(err.Error(), "spec.json") || !strings.Contains(err.Error(), "writable") {
		t.Errorf("a link to a world-writable file: got %v, want a refusal naming spec.json", err)
	}
	// A link to the directory gives the resolved path, which is what is passed on.
	good := writeAdapterDir(t)
	link := filepath.Join(t.TempDir(), "k8s")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if got, err := checkMappingDir(link, okOwner); err != nil || got != realPath(t, good) {
		t.Errorf("a linked directory: got %q, %v, want %q", got, err, realPath(t, good))
	}
	// A directory that is a file, a missing one, and a missing runtime file.
	if _, err := checkMappingDir(target, okOwner); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("a file: got %v, want not a directory", err)
	}
	if _, err := checkMappingDir(filepath.Join(good, "nope"), okOwner); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("a missing directory: got %v, want a refusal naming it", err)
	}
	if err := os.Remove(filepath.Join(good, "spec.lock")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(good, "spec.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := checkMappingDir(good, okOwner); err == nil || !strings.Contains(err.Error(), "spec.lock") || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("spec.lock as a directory: got %v, want a refusal", err)
	}
	if err := os.Remove(filepath.Join(good, "spec.lock")); err != nil {
		t.Fatal(err)
	}
	if _, err := checkMappingDir(good, okOwner); err == nil || !strings.Contains(err.Error(), "spec.lock") {
		t.Errorf("a missing spec.lock: got %v, want a refusal naming it", err)
	}
}

// mappingWorld is a world whose one source names dir as its adapter_mapping,
// and whose stub adapter says whether it takes one.
func mappingWorld(t *testing.T, dir string, takes bool) *world {
	t.Helper()
	w := newWorld(t, nil)
	w.settings.Sources[0] = []byte(strings.Replace(string(w.settings.Sources[0]), `"schedule": "PT1H",`, `"schedule": "PT1H", "adapter_mapping": "`+dir+`",`, 1))
	if dir == "" {
		w.settings.Sources[0] = []byte(strings.Replace(string(w.settings.Sources[0]), `"adapter_mapping": "",`, "", 1))
	}
	w.settings.Adapters[0].Env = append(w.settings.Adapters[0].Env, takesEnv)
	if takes {
		w.env[takesEnv] = "1"
	}
	return w
}

func TestAssemblePassesTheCheckedAbsolutePathToTheAdapter(t *testing.T) {
	t.Parallel()
	dir := writeAdapterDir(t)
	link := filepath.Join(t.TempDir(), "k8s")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	w := mappingWorld(t, link, true)
	r, err := Assemble(t.Context(), w.settings, w.boot(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	d, err := r.procs[0].Describe(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := adapter.EnvMappingDir + "=" + realPath(t, dir); !strings.Contains(d.Name, "\n"+want+"\n") && !strings.HasSuffix(d.Name, "\n"+want) {
		t.Errorf("the adapter's environment lacks %s:\n%s", want, d.Name)
	}
}

func TestAssembleRefusesAnAdapterMappingTheFilesDoNotBack(t *testing.T) {
	t.Parallel()
	dir := writeAdapterDir(t)
	if err := os.Chmod(filepath.Join(dir, "spec.lock"), 0o666); err != nil { //nolint:gosec // G302: the test makes it unsafe
		t.Fatal(err)
	}
	w := mappingWorld(t, dir, true)
	_, err := Assemble(t.Context(), w.settings, w.boot(nil))
	if err == nil || !strings.Contains(err.Error(), filepath.Join(realPath(t, dir), "spec.lock")) || !strings.Contains(err.Error(), "adapter_mapping") {
		t.Fatalf("got %v, want a refusal naming spec.lock", err)
	}
	// Through Env, the owner check is the injected one.
	w = mappingWorld(t, writeAdapterDir(t), true)
	env := w.boot(nil)
	env.CheckOwner = func(fi os.FileInfo) error {
		if fi.Name() == "adapter_mapping.yaml" {
			return errors.New("must be owned by the service user or root, not uid 12345")
		}
		return nil
	}
	if _, err := Assemble(t.Context(), w.settings, env); err == nil || !strings.Contains(err.Error(), "adapter_mapping.yaml") || !strings.Contains(err.Error(), "uid 12345") {
		t.Errorf("got %v, want the owner check applied to adapter_mapping.yaml", err)
	}
	// Not a directory.
	file := filepath.Join(t.TempDir(), "mapping.yaml")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	w = mappingWorld(t, file, true)
	if _, err := Assemble(t.Context(), w.settings, w.boot(nil)); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Errorf("got %v, want a refusal: the path is a file", err)
	}
}

func TestAssembleRefusesASourceWhoseAdapterMappingDoesNotFitItsAdapter(t *testing.T) {
	t.Parallel()
	dir := writeAdapterDir(t)
	for _, tt := range []struct {
		name  string
		dir   string
		takes bool
		want  []string
	}{
		{"set for an adapter that takes none", dir, false, []string{"github-acme", "github", "takes no adapter mapping"}},
		{"unset for an adapter that takes one", "", true, []string{"github-acme", "github", "takes an adapter mapping", "sets no adapter_mapping"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := mappingWorld(t, tt.dir, tt.takes)
			_, err := Assemble(t.Context(), w.settings, w.boot(nil))
			if err == nil {
				t.Fatal("started")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("got %v, want it to name %q", err, want)
				}
			}
		})
	}
	// A match starts: set and taken, unset and not taken.
	for _, ok := range []*world{mappingWorld(t, dir, true), mappingWorld(t, "", false)} {
		r, err := Assemble(t.Context(), ok.settings, ok.boot(nil))
		if err != nil {
			t.Fatal(err)
		}
		r.Close()
	}
}

func TestARemoteAdapterThatTakesAnAdapterMappingIsRefusedSayingWhy(t *testing.T) {
	t.Parallel()
	p := sourcePlan{remote: &adapter.Remote{}}
	err := checkTakesMapping("s", p, adapter.DescribeResult{TakesAdapterMapping: true})
	if err == nil || !strings.Contains(err.Error(), "a remote adapter can't take an adapter mapping yet") || !strings.Contains(err.Error(), "edge-cases.md") {
		t.Errorf("got %v, want the remote adapter's refusal pointing at the edge case", err)
	}
}
