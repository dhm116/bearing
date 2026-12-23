package vocab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
)

// Limits on an operator module, so a mistaken file cannot exhaust memory.
const (
	maxOperatorBytes = 1 << 20
	maxOperatorTerms = 5000
	// DefaultGitTimeout bounds the whole of git's check of a module.
	DefaultGitTimeout = 30 * time.Second
	maxGitOutput      = 4 << 20
)

// ErrOperatorModule matches every refusal of an operator module.
var ErrOperatorModule = errors.New("operator module")

// OperatorPin is where the operator module comes from. Nothing is trusted
// until it is verified against Commit through git, or against SHA256.
type OperatorPin struct {
	// Repo is an https or ssh URL with no userinfo.
	Repo string
	// Path is the module file's path in the repository, relative, with no ".."
	// segment.
	Path string
	// Commit is the full commit SHA: a branch, a tag or a short SHA is refused,
	// because each can name other bytes tomorrow.
	Commit string
	// SHA256 is the file's checksum, hex. Optional, but it is the only check
	// that can run when git cannot reach Repo.
	SHA256 string
	// File is the local copy that is read.
	File string
}

var (
	fullSHA  = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	sumHex   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	repoPath = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)
	kindName = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	predName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Validate checks the pin's shape. It reads and runs nothing.
func (p OperatorPin) Validate() error {
	if err := checkOrigin(p.Repo, p.Path, p.Commit, p.SHA256); err != nil {
		return err
	}
	if p.File == "" {
		return errors.New("file, the local copy to read, is required")
	}
	return nil
}

// checkOrigin checks where a module says it came from: an https or ssh repo
// with no credentials, a relative path in it, a full commit SHA and an
// optional sha256.
func checkOrigin(repo, file, commit, sum string) error {
	p := OperatorPin{Repo: repo, Path: file, Commit: commit, SHA256: sum}
	u, err := url.Parse(p.Repo)
	switch {
	case err != nil || (u.Scheme != "https" && u.Scheme != "ssh"):
		return fmt.Errorf("repo must be an https or ssh URL: git is never given another kind of address")
	case u.Host == "" || strings.HasPrefix(u.Hostname(), "-") || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(p.Repo, " \t\r\n"):
		return errors.New("repo must be a URL with a host, and no query or fragment")
	case u.User != nil && !sshUserOnly(u):
		return errors.New("repo may carry a user name only for ssh (ssh://git@host/...), and never a password: a credential belongs in git's own configuration")
	case !repoPath.MatchString(p.Path) || slices.Contains(strings.Split(p.Path, "/"), ".."):
		return fmt.Errorf("path %q must be a relative path in the repository, with no \"..\"", clip(p.Path))
	case !fullSHA.MatchString(p.Commit):
		return fmt.Errorf("commit %q must be a full lower-case commit SHA: a branch, a tag or a short SHA can name other bytes later", clip(p.Commit))
	case p.SHA256 != "" && !sumHex.MatchString(p.SHA256):
		return errors.New("sha256 must be 64 lower-case hex digits")
	}
	return nil
}

// sshUserOnly reports whether u is an ssh URL whose userinfo is a user name
// alone, one that cannot be read as an option.
func sshUserOnly(u *url.URL) bool {
	_, hasPassword := u.User.Password()
	name := u.User.Username()
	return u.Scheme == "ssh" && !hasPassword && name != "" && !strings.HasPrefix(name, "-")
}

func clip(s string) string {
	if len(s) > 64 {
		return s[:64] + "..."
	}
	return s
}

// GitRunner runs git with args in dir under env alone, never through a shell,
// and returns its standard output. Tests replace it.
type GitRunner func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error)

// OperatorLoader reads and verifies the operator module. Its zero value runs
// the git on PATH, with the process's environment and os.ReadFile.
type OperatorLoader struct {
	// Git is nil for the git on PATH.
	Git GitRunner
	// Getenv chooses what git sees of the environment; nil means os.Getenv.
	Getenv func(string) string
	// Timeout bounds git's whole check; zero means DefaultGitTimeout.
	Timeout time.Duration
}

// errMismatch means git reached the repository and the bytes differ, or the
// commit lacks the path: unlike an unreachable repository it is never a
// reason to fall back to the checksum.
var errMismatch = errors.New("differs from the commit")

// Load reads the pin's local copy and verifies it, then parses it. Git checks
// the bytes against the commit when it can reach the repository; the sha256,
// when pinned, is checked too. It fails when no check could run or one failed,
// naming the file, and never parses bytes it has not verified.
func (l OperatorLoader) Load(ctx context.Context, p OperatorPin) (Module, error) {
	if err := p.Validate(); err != nil {
		return Module{}, fmt.Errorf("vocab: operator module: %w: %w", ErrOperatorModule, err)
	}
	fail := func(format string, args ...any) (Module, error) {
		return Module{}, fmt.Errorf("vocab: operator module %s: %w: "+format, append([]any{p.File, ErrOperatorModule}, args...)...)
	}
	b, err := readLimited(p.File, maxOperatorBytes)
	if err != nil {
		return fail("%v", err)
	}
	sum := sha256.Sum256(b)
	got := hex.EncodeToString(sum[:])
	if p.SHA256 != "" && got != p.SHA256 {
		return fail("its sha256 is %s, the pin says %s", got, p.SHA256)
	}
	var passed []string
	gitErr := l.verifyGit(ctx, p, b)
	switch {
	case gitErr == nil:
		passed = append(passed, "commit")
	case errors.Is(gitErr, errMismatch):
		return fail("%v", gitErr)
	}
	if p.SHA256 != "" {
		passed = append(passed, "sha256")
	}
	if len(passed) == 0 {
		return fail("no check could run: git could not reach %s (%v) and no sha256 is pinned", p.Repo, gitErr)
	}
	m, err := ParseOperator(b)
	if err != nil {
		return fail("%v", err)
	}
	m.Source = Source{Repo: p.Repo, Path: p.Path, Commit: p.Commit, SHA256: got, VerifiedBy: strings.Join(passed, "+")}
	return m, nil
}

// readLimited reads a regular file of at most limit bytes.
func readLimited(file string, limit int64) ([]byte, error) {
	f, err := os.Open(file) //nolint:gosec // G304: the operator names the file, and the bytes are verified before use
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("is not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("is larger than %d bytes", limit)
	}
	return b, nil
}

// verifyGit fetches the commit into a throwaway bare repository and compares
// the file at the commit with b. Any failure to run git or reach the
// repository is returned plain, so the caller may fall back to the checksum;
// a path the commit lacks, or other bytes, wrap errMismatch.
func (l OperatorLoader) verifyGit(ctx context.Context, p OperatorPin, b []byte) error {
	git := l.Git
	if git == nil {
		git = execGit
	}
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = DefaultGitTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "bearing-vocab-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	env := l.gitEnv()
	if _, err := git(ctx, dir, env, "init", "--bare", "--quiet"); err != nil {
		return fmt.Errorf("git init: %w", err)
	}
	// "--" ends the options, so the repository can never be read as one.
	if _, err := git(ctx, dir, env, "fetch", "--quiet", "--depth=1", "--no-tags", "--no-recurse-submodules", "--", p.Repo, p.Commit); err != nil {
		return fmt.Errorf("git fetch: %w", err)
	}
	// Commit is hex and Path starts with a letter or digit: neither can be an option.
	want, err := git(ctx, dir, env, "cat-file", "blob", p.Commit+":"+path.Clean(p.Path))
	if err != nil {
		return fmt.Errorf("%w: commit %s has no file %s: %w", errMismatch, p.Commit, p.Path, err)
	}
	if !bytes.Equal(want, b) {
		return fmt.Errorf("%w: the file is not the one in commit %s", errMismatch, p.Commit)
	}
	return nil
}

// gitEnv is all of git's environment: no prompt for a password, a passphrase
// or a host key, only the https and ssh transports, and the few variables a
// connection needs.
func (l OperatorLoader) gitEnv() []string {
	getenv := l.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=https:ssh", "GIT_CONFIG_NOSYSTEM=1", "GIT_SSH_COMMAND=ssh -o BatchMode=yes"}
	for _, n := range []string{"PATH", "HOME", "SSH_AUTH_SOCK", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v := getenv(n); v != "" {
			env = append(env, n+"="+v)
		}
	}
	return env
}

// execGit runs the git on PATH.
func execGit(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // G204: a fixed program with an argument list and no shell; the arguments were validated
	cmd.Dir, cmd.Env = dir, env
	cmd.WaitDelay = time.Second
	var out, stderr limitedBuffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("git did not finish in time: %w", ctx.Err())
		}
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(clip(stderr.String())))
	}
	return out.Bytes(), nil
}

// limitedBuffer keeps at most maxGitOutput bytes and drops the rest.
type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := maxGitOutput - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// operatorFile is the operator module's YAML, the shape of core.yaml with an
// extends for a kind's parent and an optional identity. Names in domain, range and extends are written
// as settings write them: bare or core: for a core kind, full, short or
// aliased for another, so a kind of the module itself is com.acme:Workload.
type operatorFile struct {
	Namespace string         `yaml:"namespace"`
	Version   string         `yaml:"version"`
	Terms     []operatorTerm `yaml:"terms"`
}

type operatorTerm struct {
	Name        string   `yaml:"name"`
	Is          string   `yaml:"is"`
	Type        string   `yaml:"type"`
	Cardinality string   `yaml:"cardinality"`
	Conflict    string   `yaml:"conflict"`
	Domain      []string `yaml:"domain"`
	Range       []string `yaml:"range"`
	Extends     string   `yaml:"extends"`
	Identity    bool     `yaml:"identity"`
}

// ParseOperator decodes and checks an operator module's YAML. Names within
// the module are bare; its terms' Domain, Range and Extends keep the names
// as written, for the caller to resolve. It sets no Source.
func ParseOperator(b []byte) (Module, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var f operatorFile
	if err := dec.Decode(&f); err != nil {
		return Module{}, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Module{}, errors.New("more than one YAML document")
	}
	switch {
	case !ValidNamespace(f.Namespace):
		return Module{}, fmt.Errorf("namespace %q must be a reverse domain such as com.acme", clip(f.Namespace))
	case f.Namespace == CoreNamespace || CoreLast(f.Namespace):
		return Module{}, fmt.Errorf("namespace %s: its last segment, core, is reserved for %s", f.Namespace, CoreNamespace)
	case f.Version == "":
		return Module{}, errors.New("version is required")
	case len(f.Terms) > maxOperatorTerms:
		return Module{}, fmt.Errorf("more than %d terms", maxOperatorTerms)
	}
	m := Module{Namespace: f.Namespace, Version: f.Version}
	seen := map[string]bool{}
	for _, t := range f.Terms {
		if seen[t.Name] {
			return Module{}, fmt.Errorf("term %s: defined twice", clip(t.Name))
		}
		seen[t.Name] = true
		term, err := t.term()
		if err != nil {
			return Module{}, fmt.Errorf("term %s: %w", clip(t.Name), err)
		}
		m.Terms = append(m.Terms, term)
	}
	return m, nil
}

func (t operatorTerm) term() (Term, error) {
	typ, err := shortEnum(t.Is, "TERM_TYPE_", modelv1alpha1.TermType_value)
	if err != nil {
		return Term{}, fmt.Errorf("is: %w", err)
	}
	out := Term{Name: t.Name, Type: modelv1alpha1.TermType(typ), Domain: t.Domain, Range: t.Range, Extends: t.Extends, Identity: t.Identity}
	if out.Type == modelv1alpha1.TermType_TERM_TYPE_KIND {
		if !kindName.MatchString(t.Name) {
			return Term{}, errors.New("a kind is named with a capital letter, then letters and digits")
		}
		if t.Type != "" || t.Cardinality != "" || t.Conflict != "" || t.Domain != nil || t.Range != nil {
			return Term{}, errors.New("a kind has no type, cardinality, conflict, domain or range")
		}
		return out, nil
	}
	if !predName.MatchString(t.Name) {
		return Term{}, errors.New("an attribute or relation is named with lower-case letters, digits and _")
	}
	if t.Extends != "" {
		return Term{}, errors.New("only a kind extends another")
	}
	if t.Identity {
		return Term{}, errors.New("only a kind carries identity")
	}
	if (out.Type == modelv1alpha1.TermType_TERM_TYPE_RELATION) != (t.Type == "") {
		return Term{}, errors.New("an attribute needs a type, and a relation has none")
	}
	if out.Type == modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE && t.Range != nil {
		return Term{}, errors.New("an attribute has no range")
	}
	if out.Type == modelv1alpha1.TermType_TERM_TYPE_RELATION && len(t.Range) == 0 {
		return Term{}, errors.New("a relation needs a range")
	}
	if t.Type != "" {
		v, err := shortEnum(t.Type, "VALUE_TYPE_", modelv1alpha1.ValueType_value)
		if err != nil {
			return Term{}, fmt.Errorf("type: %w", err)
		}
		out.ValueType = modelv1alpha1.ValueType(v)
	}
	card, err := shortEnum(t.Cardinality, "CARDINALITY_", modelv1alpha1.Cardinality_value)
	if err != nil {
		return Term{}, fmt.Errorf("cardinality: %w", err)
	}
	conflict, err := shortEnum(t.Conflict, "CONFLICT_POLICY_", modelv1alpha1.ConflictPolicy_value)
	if err != nil {
		return Term{}, fmt.Errorf("conflict: %w", err)
	}
	out.Cardinality, out.Conflict = modelv1alpha1.Cardinality(card), modelv1alpha1.ConflictPolicy(conflict)
	return out, nil
}

// shortEnum is the value of the enum constant named prefix plus short,
// upper-cased, refusing a name the enum lacks and its zero value.
func shortEnum(short, prefix string, values map[string]int32) (int32, error) {
	v, ok := values[prefix+strings.ToUpper(short)]
	if !ok || v == 0 {
		return 0, fmt.Errorf("%q is not one of the %s names", clip(short), strings.ToLower(strings.TrimSuffix(prefix, "_")))
	}
	return v, nil
}

// Pins are the operator's namespace pins: namespace to the one adapter that
// may publish it (ADR 13). A namespace nobody pinned belongs to the first
// adapter that claims it, and a second claimant is refused.
type Pins map[string]string

// Allows reports whether namespace is pinned to adapter.
func (p Pins) Allows(namespace, adapter string) bool {
	owner, ok := p[namespace]
	return ok && owner == adapter
}
