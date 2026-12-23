package vocab

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const acmeModule = `namespace: com.acme
version: 1.2.0
terms:
  - name: Workload
    is: kind
    extends: Component
  - name: shift
    is: attribute
    type: string
    cardinality: one
    conflict: none
    domain: [com.acme:Workload]
`

const (
	fakeCommit = "0123456789abcdef0123456789abcdef01234567"
	acmeRepo   = "https://github.com/acme/vocab"
)

func sumOf(s string) string {
	b := sha256.Sum256([]byte(s))
	return hex.EncodeToString(b[:])
}

// pinFor writes body to a temp file and pins it by checksum.
func pinFor(t *testing.T, body string) OperatorPin {
	t.Helper()
	file := filepath.Join(t.TempDir(), "acme.yaml")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return OperatorPin{Repo: acmeRepo, Path: "vocab/acme.yaml", Commit: fakeCommit, SHA256: sumOf(body), File: file}
}

func noGit(context.Context, string, []string, ...string) ([]byte, error) {
	return nil, errors.New("no network in this test")
}

func TestOperatorRefusesABranchATagOrAShortSHA(t *testing.T) {
	t.Parallel()
	for name, ref := range map[string]string{
		"a branch":        "main",
		"a tag":           "v1.2.0",
		"a short sha":     fakeCommit[:7],
		"an upper-case":   strings.ToUpper(fakeCommit),
		"a ref with path": "refs/heads/main",
		"nothing":         "",
		"a sha plus text": fakeCommit + "0",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := pinFor(t, acmeModule)
			p.Commit = ref
			_, err := OperatorLoader{Git: noGit}.Load(t.Context(), p)
			if !errors.Is(err, ErrOperatorModule) || !strings.Contains(err.Error(), "full lower-case commit SHA") {
				t.Fatalf("got %v, want a refusal asking for a full commit SHA", err)
			}
		})
	}
	if _, err := (OperatorLoader{Git: noGit}).Load(t.Context(), pinFor(t, acmeModule)); err != nil {
		t.Fatalf("a full SHA: %v", err)
	}
}

func TestOperatorOneChangedByteStopsTheLoadNamingTheFile(t *testing.T) {
	t.Parallel()
	p := pinFor(t, acmeModule)
	b, err := os.ReadFile(p.File)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)-2] ^= 1                                       // one bit of the last term
	if err := os.WriteFile(p.File, b, 0o600); err != nil { //nolint:gosec // G703: a temp file of the test
		t.Fatal(err)
	}
	_, err = OperatorLoader{Git: noGit}.Load(t.Context(), p)
	if err == nil || !strings.Contains(err.Error(), p.File) || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("got %v, want a sha256 failure naming %s", err, p.File)
	}
}

func TestOperatorStopsWhenNeitherCheckCanRun(t *testing.T) {
	t.Parallel()
	p := pinFor(t, acmeModule)
	p.SHA256 = ""
	_, err := OperatorLoader{Git: noGit}.Load(t.Context(), p)
	if err == nil || !strings.Contains(err.Error(), "no check could run") || !strings.Contains(err.Error(), acmeRepo) {
		t.Fatalf("got %v, want a refusal that no check could run, naming the repository", err)
	}
}

func TestOperatorChecksWithTheChecksumWhenGitCannotReachTheRepository(t *testing.T) {
	t.Parallel()
	p := pinFor(t, acmeModule)
	m, err := OperatorLoader{Git: noGit}.Load(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	want := Source{Repo: acmeRepo, Path: "vocab/acme.yaml", Commit: fakeCommit, SHA256: sumOf(acmeModule), VerifiedBy: "sha256"}
	if m.Source != want {
		t.Errorf("source got %+v, want %+v", m.Source, want)
	}
	if m.Namespace != "com.acme" || m.Version != "1.2.0" || len(m.Terms) != 2 || m.Terms[0].Extends != "Component" {
		t.Errorf("module got %+v", m)
	}
}

// recorder is a git that records how it was called and reaches nothing.
type recorder struct {
	mu    sync.Mutex
	calls [][]string
	envs  [][]string
	deadl []bool
}

func (r *recorder) run(ctx context.Context, _ string, env []string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := ctx.Deadline()
	r.calls, r.envs, r.deadl = append(r.calls, slices.Clone(args)), append(r.envs, slices.Clone(env)), append(r.deadl, ok)
	if args[0] == "fetch" {
		return nil, errors.New("unreachable")
	}
	return nil, nil
}

func TestOperatorRunsGitWithAnArgumentListAndNoPromptUnderATimeout(t *testing.T) {
	t.Parallel()
	r := &recorder{}
	p := pinFor(t, acmeModule)
	_, _ = OperatorLoader{Git: r.run, Getenv: func(n string) string {
		return map[string]string{"HOME": "/home/svc", "SSH_AUTH_SOCK": "/run/agent", "BEARING_STORE_PASSWORD": "canary"}[n]
	}}.Load(t.Context(), p)
	if len(r.calls) == 0 {
		t.Fatal("git was not run")
	}
	for i, args := range r.calls {
		if !r.deadl[i] {
			t.Errorf("git %v ran without a timeout", args)
		}
		env := strings.Join(r.envs[i], "\n")
		for _, want := range []string{"GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=https:ssh", "HOME=/home/svc", "SSH_AUTH_SOCK=/run/agent"} {
			if !strings.Contains(env, want) {
				t.Errorf("git %v: environment lacks %s", args, want)
			}
		}
		if strings.Contains(env, "canary") {
			t.Errorf("git %v: the environment leaks the server's variables: %s", args, env)
		}
		// Whatever follows -- is data, so no value we pass can be an option.
		for j, a := range args {
			if (a == acmeRepo || a == fakeCommit) && args[0] == "fetch" && !slices.Contains(args[:j], "--") {
				t.Errorf("git %v: %s is not after --", args, a)
			}
			if strings.ContainsAny(a, ";|&$`") {
				t.Errorf("git %v: %q looks like shell syntax", args, a)
			}
		}
	}
	var fetch []string
	for _, args := range r.calls {
		if args[0] == "fetch" {
			fetch = args
		}
	}
	// Both values after -- are data: neither can be read as an option.
	if i := slices.Index(fetch, "--"); i < 0 || fetch[i+1] != acmeRepo || fetch[i+2] != fakeCommit || len(fetch) != i+3 {
		t.Errorf("fetch = %v, want the repository and the commit as the only arguments after --", fetch)
	}
}

func TestOperatorStopsAHungGitAtTheTimeoutAndFallsBackToTheChecksum(t *testing.T) {
	t.Parallel()
	hang := func(ctx context.Context, _ string, _ []string, _ ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	p := pinFor(t, acmeModule)
	start := time.Now()
	m, err := OperatorLoader{Git: hang, Timeout: 20 * time.Millisecond}.Load(t.Context(), p)
	if err != nil || m.Source.VerifiedBy != "sha256" {
		t.Fatalf("got %+v, %v, want the checksum to carry a hung git", m.Source, err)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("the load waited far longer than the timeout")
	}
	p.SHA256 = ""
	if _, err := (OperatorLoader{Git: hang, Timeout: 20 * time.Millisecond}).Load(t.Context(), p); err == nil || !strings.Contains(err.Error(), "no check could run") {
		t.Errorf("got %v, want a refusal with no checksum to fall back to", err)
	}
}

func TestOperatorAcceptsOnlyHTTPSAndSSHURLsWithNoUserinfo(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{"https://github.com/acme/vocab", "https://git.example.com:8443/a/b.git", "ssh://github.com/acme/vocab.git", "ssh://git@github.com/acme/vocab.git"} {
		p := pinFor(t, acmeModule)
		p.Repo = repo
		if err := p.Validate(); err != nil {
			t.Errorf("%s: %v", repo, err)
		}
	}
	for _, repo := range []string{
		"http://github.com/acme/vocab", "git://github.com/acme/vocab", "file:///srv/vocab.git", "/srv/vocab.git",
		"git@github.com:acme/vocab.git", "ssh://git:secret@github.com/acme/vocab.git", "ssh://-oProxyCommand=touch@github.com/acme/vocab.git", "ssh://@github.com/acme/vocab.git", "https://git@github.com/acme/vocab",
		"ssh://-oProxyCommand=touch%20x/repo", "https://-x/repo", "https://user:token@github.com/acme/vocab",
		"https://github.com/acme/vocab?x=1", "https://github.com/acme/vocab#frag", "-oProxyCommand=touch /tmp/x",
		"ext::sh -c touch% /tmp/x", "https://", "https://github.com/acme/vocab with space", "",
	} {
		p := pinFor(t, acmeModule)
		p.Repo = repo
		if err := p.Validate(); err == nil {
			t.Errorf("%q accepted", repo)
		}
	}
	for _, path := range []string{"/etc/passwd", "../vocab.yaml", "a/../../b.yaml", "-x.yaml", "", "a b.yaml"} {
		p := pinFor(t, acmeModule)
		p.Path = path
		if err := p.Validate(); err == nil {
			t.Errorf("path %q accepted", path)
		}
	}
}

// gitRepo makes a repository holding body at path, bare and fetchable by any
// SHA, and returns its location and the commit.
func gitRepo(t *testing.T, path, body string) (repo, commit string) {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	work := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), bin, args...) //nolint:gosec // G204: the git on PATH, in a repository the test makes
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(work, "init", "--quiet", "-b", "main")
	if err := os.MkdirAll(filepath.Join(work, filepath.Dir(path)), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, path), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	run(work, "add", path)
	run(work, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "vocab")
	commit = run(work, "rev-parse", "HEAD")
	bare := filepath.Join(t.TempDir(), "vocab.git")
	run(work, "clone", "--quiet", "--bare", work, bare)
	run(bare, "config", "uploadpack.allowAnySHA1InWant", "true")
	return bare, commit
}

// localGit is the real git, with the pinned URL swapped for a local
// repository and the protocol limit lifted for it: the network is never used.
func localGit(t *testing.T, url, local string) GitRunner {
	t.Helper()
	return func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
		args = slices.Clone(args)
		for i, a := range args {
			if a == url {
				args[i] = local
			}
		}
		env = append(slices.DeleteFunc(slices.Clone(env), func(e string) bool { return strings.HasPrefix(e, "GIT_ALLOW_PROTOCOL=") }), "GIT_ALLOW_PROTOCOL=file")
		return execGit(ctx, dir, env, args...)
	}
}

func TestOperatorVerifiesTheFileAgainstTheCommitThroughGit(t *testing.T) {
	t.Parallel()
	repo, commit := gitRepo(t, "vocab/acme.yaml", acmeModule)
	p := pinFor(t, acmeModule)
	p.Commit = commit
	l := OperatorLoader{Git: localGit(t, acmeRepo, repo), Getenv: os.Getenv}

	m, err := l.Load(t.Context(), p)
	if err != nil || m.Source.VerifiedBy != "commit+sha256" {
		t.Fatalf("got %+v, %v, want the commit and the checksum both passed", m.Source, err)
	}
	p.SHA256 = ""
	if m, err = l.Load(t.Context(), p); err != nil || m.Source.VerifiedBy != "commit" || m.Source.SHA256 != sumOf(acmeModule) {
		t.Fatalf("no checksum pinned: got %+v, %v, want only the commit, and the file's sum recorded", m.Source, err)
	}

	// A local copy that differs from the commit stops the load, even though the
	// checksum, pinned from the edited copy, matches: git reached the repository.
	edited := strings.Replace(acmeModule, "Workload", "Workflow", 1)
	q := pinFor(t, edited)
	q.Commit = commit
	if _, err := l.Load(t.Context(), q); err == nil || !strings.Contains(err.Error(), "not the one in commit") || !strings.Contains(err.Error(), q.File) {
		t.Errorf("an edited copy: got %v, want a refusal naming the file and the commit", err)
	}
	// A path the commit lacks is a mismatch too.
	r := pinFor(t, acmeModule)
	r.Commit, r.Path = commit, "vocab/other.yaml"
	if _, err := l.Load(t.Context(), r); err == nil || !strings.Contains(err.Error(), "has no file vocab/other.yaml") {
		t.Errorf("a missing path: got %v, want a refusal", err)
	}
	// A commit the repository lacks cannot be reached; the checksum carries it.
	s := pinFor(t, acmeModule)
	s.Commit = fakeCommit
	if m, err = l.Load(t.Context(), s); err != nil || m.Source.VerifiedBy != "sha256" {
		t.Errorf("an unreachable commit: got %+v, %v, want the checksum to carry it", m.Source, err)
	}
	s.SHA256 = ""
	if _, err := l.Load(t.Context(), s); err == nil {
		t.Error("an unreachable commit and no checksum: accepted")
	}
}

func TestParseOperatorRefusesWhatCoreWouldShadowOrANonsenseShape(t *testing.T) {
	t.Parallel()
	edit := func(from, to string) string { return strings.Replace(acmeModule, from, to, 1) }
	for name, tc := range map[string]struct{ yaml, want string }{
		"the core's namespace":       {edit("com.acme", "com.dougmccall.bearing.core"), "reserved"},
		"a namespace ending in core": {edit("com.acme", "com.acme.core"), "reserved"},
		"a bare namespace":           {edit("com.acme", "acme"), "reverse domain"},
		"no version":                 {edit("version: 1.2.0\n", ""), "version is required"},
		"a lower-case kind":          {edit("name: Workload", "name: workload"), "capital"},
		"an upper-case attribute":    {edit("name: shift", "name: Shift"), "lower-case"},
		"a kind with a shape":        {edit("is: kind\n    extends", "is: kind\n    cardinality: one\n    extends"), "a kind has no"},
		"an attribute with identity": {edit("type: string", "type: string\n    identity: true"), "only a kind carries identity"},
		"an unknown type":            {edit("type: string", "type: text"), "type"},
		"an unknown field":           {edit("extends:", "parent:"), "field parent"},
		"two documents":              {acmeModule + "---\nnamespace: x\n", "more than one"},
		"an unknown is":              {edit("is: attribute", "is: thing"), "term_type"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseOperator([]byte(tc.yaml)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

func TestPinsLetOnlyTheNamedAdapterClaimAPinnedNamespace(t *testing.T) {
	t.Parallel()
	p := Pins{"io.k8s": "kubernetes"}
	if !p.Allows("io.k8s", "kubernetes") || p.Allows("io.k8s", "other") || p.Allows("com.github", "github") || p.Allows("io.k8s", "") {
		t.Error("Allows should hold only for the pinned adapter of a pinned namespace")
	}
	if (Pins{}).Allows("", "") {
		t.Error("nothing is pinned to nothing")
	}
}

func TestOperatorPinRefusesABadChecksumOrNoFile(t *testing.T) {
	t.Parallel()
	p := pinFor(t, acmeModule)
	p.SHA256 = strings.ToUpper(p.SHA256)
	if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("an upper-case checksum: got %v", err)
	}
	p = pinFor(t, acmeModule)
	p.File = ""
	if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "file") {
		t.Errorf("no file: got %v", err)
	}
}

func TestOperatorLoadRefusesAFileItCannotUseNamingIt(t *testing.T) {
	t.Parallel()
	l := OperatorLoader{Git: noGit}
	p := pinFor(t, acmeModule)
	p.File = filepath.Join(t.TempDir(), "missing.yaml")
	if _, err := l.Load(t.Context(), p); err == nil || !strings.Contains(err.Error(), p.File) {
		t.Errorf("a missing file: got %v, want it named", err)
	}
	p.File = t.TempDir() // a directory
	if _, err := l.Load(t.Context(), p); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a directory: got %v", err)
	}
	big := pinFor(t, strings.Repeat("#", maxOperatorBytes+1))
	if _, err := l.Load(t.Context(), big); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("a file over the limit: got %v", err)
	}
	// Bytes that verify but are not a module are refused after the check, naming the file.
	bad := pinFor(t, "namespace: [")
	if _, err := l.Load(t.Context(), bad); err == nil || !strings.Contains(err.Error(), bad.File) {
		t.Errorf("a verified file that is not YAML: got %v, want it named", err)
	}
}

func TestParseOperatorRefusesTooManyTermsAndMalformedShapes(t *testing.T) {
	t.Parallel()
	var many strings.Builder
	many.WriteString("namespace: com.acme\nversion: 1\nterms:\n")
	for i := range maxOperatorTerms + 1 {
		many.WriteString("  - {name: K" + strconv.Itoa(i) + ", is: kind}\n")
	}
	if _, err := ParseOperator([]byte(many.String())); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("too many terms: got %v", err)
	}
	attr := func(extra string) string {
		return "namespace: com.acme\nversion: 1\nterms:\n  - {name: x, is: attribute, type: string, cardinality: one, conflict: none" + extra + "}\n"
	}
	for name, tc := range map[string]struct{ yaml, want string }{
		"an attribute with a range": {attr(", range: [Component]"), "no range"},
		"a bad cardinality":         {strings.Replace(attr(""), "cardinality: one", "cardinality: lots", 1), "cardinality"},
		"a bad conflict":            {strings.Replace(attr(""), "conflict: none", "conflict: maybe", 1), "conflict"},
		"a relation with a type":    {"namespace: com.acme\nversion: 1\nterms:\n  - {name: r, is: relation, type: string, cardinality: one, conflict: none, range: [Component]}\n", "relation has none"},
	} {
		if _, err := ParseOperator([]byte(tc.yaml)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
	if _, err := ParseOperator([]byte(attr(""))); err != nil {
		t.Errorf("a plain attribute: %v", err)
	}
}

func TestExecGitReportsAFailureWithItsStderrAndStopsAtTheDeadline(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	env := []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
	if out, err := execGit(t.Context(), dir, env, "--version"); err != nil || !strings.HasPrefix(string(out), "git version") {
		t.Errorf("git --version = %q, %v", out, err)
	}
	if _, err := execGit(t.Context(), dir, env, "no-such-subcommand"); err == nil || !strings.Contains(err.Error(), "no-such-subcommand") {
		t.Errorf("a bad subcommand: got %v, want git's complaint", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := execGit(ctx, dir, env, "--version"); err == nil || !strings.Contains(err.Error(), "in time") {
		t.Errorf("a cancelled context: got %v, want a timeout error", err)
	}
}

func TestLimitedBufferKeepsTheFirstBytesAndReportsAllWritten(t *testing.T) {
	t.Parallel()
	var b limitedBuffer
	chunk := make([]byte, maxGitOutput/2+1)
	for range 3 {
		if n, err := b.Write(chunk); err != nil || n != len(chunk) {
			t.Fatalf("Write = %d, %v, want all %d reported", n, err, len(chunk))
		}
	}
	if b.Len() != maxGitOutput {
		t.Errorf("kept %d bytes, want %d", b.Len(), maxGitOutput)
	}
}
