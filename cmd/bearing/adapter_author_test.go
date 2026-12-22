package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"bearing.example/internal/testkit"
)

const (
	k8sSpec    = "../../adapters/openapi/spec/testdata/k8s.json"
	githubSpec = "../../adapters/openapi/spec/testdata/github.json"
)

var (
	canaryEnv   = testkit.Canary("env:DB_PASSWORD")
	canaryLabel = testkit.Canary("label:cost-center")
	canaries    = []string{canaryEnv, canaryLabel}
)

func authorEnvFor(getenv func(string) string) authorEnv {
	return authorEnv{HTTP: http.DefaultClient, Getenv: getenv, Version: "dev"}
}

func noEnv(string) string { return "" }

// runAuthor runs one `bearing adapter ...` command as main would dispatch it.
func runAuthor(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runWith(t.Context(), queryEnv{Getenv: noEnv}, append([]string{"adapter"}, args...), &out)
	return out.String(), err
}

// assertFixturesCarryCanaries fails unless every canary is in a fixture, so a
// clean leak check is not a check of nothing.
func assertFixturesCarryCanaries(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "fixtures"))
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, "fixtures", e.Name())) //nolint:gosec // a temp file
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
	}
	for _, c := range canaries {
		if !strings.Contains(all.String(), c) {
			t.Fatalf("the fixtures do not carry canary %q", c)
		}
	}
}

func initK8s(t *testing.T, extra ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "k8s")
	var out bytes.Buffer
	args := append([]string{"k8s", "--spec", k8sSpec, "--dir", dir}, extra...)
	if err := adapterInit(t.Context(), authorEnvFor(noEnv), args, &out); err != nil {
		t.Fatalf("adapter init: %v\n%s", err, out.String())
	}
	return dir
}

func edit(t *testing.T, path string, f func(string) string) {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // a temp file
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(f(string(b))), 0o600); err != nil {
		t.Fatal(err)
	}
}

func replaceOnce(t *testing.T, from, to string) func(string) string {
	t.Helper()
	return func(s string) string {
		if !strings.Contains(s, from) {
			t.Fatalf("no %q to replace in:\n%s", from, s)
		}
		return strings.Replace(s, from, to, 1)
	}
}

func fixture(t *testing.T, dir, name string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixtures", name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func deploymentItem(name, ns string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": name, "namespace": ns, "uid": "uid-" + name, "labels": map[string]any{"team": ns, "cost-center": canaryLabel}},
		"spec": map[string]any{"replicas": 2, "template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{
			"name": "app", "image": "registry.test/" + name + ":1", "env": []any{map[string]any{"name": "DB_PASSWORD", "value": canaryEnv}},
		}}}}},
	}
}

// readyK8s is an init'd directory with its TODOs filled in and fixtures that
// carry the canaries.
func readyK8s(t *testing.T) string {
	t.Helper()
	dir := initK8s(t)
	edit(t, filepath.Join(dir, "adapter_mapping.yaml"), func(s string) string {
		return strings.NewReplacer("namespace: TODO", "namespace: io.test.k8s", "key_namespace: TODO", "key_namespace: kubernetes").Replace(s)
	})
	fixture(t, dir, "namespaces.json", map[string]any{"path": "/api/v1/namespaces", "query": "limit=100", "body": map[string]any{
		"metadata": map[string]any{}, "items": []any{map[string]any{"metadata": map[string]any{"name": "billing", "uid": "u-b"}}},
	}})
	fixture(t, dir, "deployments.json", map[string]any{"path": "/apis/apps/v1/namespaces/billing/deployments", "query": "limit=100", "body": map[string]any{
		"items": []any{deploymentItem("billing-core", "billing")},
	}})
	return dir
}

func TestAdapterInitWritesADR14sDirectoryAndMiddlewareOnlyWithTheFlag(t *testing.T) {
	t.Parallel()
	dir := initK8s(t)
	for _, name := range []string{"adapter_mapping.yaml", "spec.lock", "spec.json", "fixtures/.gitkeep", "testdata/.gitkeep"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("init wrote no %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "middleware.go")); err == nil {
		t.Error("init wrote middleware.go without --middleware")
	}
	with := initK8s(t, "--middleware")
	src, err := os.ReadFile(filepath.Join(with, "middleware.go")) //nolint:gosec // a temp file
	if err != nil {
		t.Fatalf("init --middleware wrote no middleware.go: %v", err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "middleware.go", src, parser.AllErrors); err != nil {
		t.Errorf("middleware.go is not Go: %v\n%s", err, src)
	}
	embeds := regexp.MustCompile(`//go:embed (\S+)`).FindAllStringSubmatch(string(src), -1)
	var got []string
	for _, m := range embeds {
		got = append(got, m[1])
	}
	if strings.Join(got, ",") != "adapter_mapping.yaml,spec.lock,spec.json" {
		t.Errorf("middleware.go embeds %v, want exactly the three runtime files by name", got)
	}
	if strings.Contains(string(src), "fixtures") || strings.Contains(string(src), "testdata") {
		t.Error("middleware.go mentions fixtures or testdata")
	}
}

func TestAdapterInitDefaultsTheDirectoryToAdaptersNameAndNeverOverwrites(t *testing.T) {
	t.Parallel()
	dir := initK8s(t)
	var out bytes.Buffer
	err := adapterInit(t.Context(), authorEnvFor(noEnv), []string{"k8s", "--spec", k8sSpec, "--dir", dir}, &out)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("a second init into the same directory = %v, want a refusal", err)
	}
	for _, bad := range []string{"../escape", "Upper", "with space", ""} {
		if err := adapterInit(t.Context(), authorEnvFor(noEnv), []string{bad, "--spec", k8sSpec, "--dir", t.TempDir() + "/x"}, &out); err == nil {
			t.Errorf("init accepted the name %q", bad)
		}
	}
	if err := adapterInit(t.Context(), authorEnvFor(noEnv), []string{"x"}, &out); err == nil {
		t.Error("init without --spec succeeded")
	}
}

func TestAdapterInitNamesTheSchemaPinnedToAReleaseTagOnTheFirstLine(t *testing.T) {
	t.Parallel()
	for ver, ref := range map[string]string{"v1.2.3": "v1.2.3", "v0.1.0-rc.1": "v0.1.0-rc.1", "dev": "main", "": "main", "v1.2.3-dirty+x": "main"} {
		dir := filepath.Join(t.TempDir(), "k8s")
		env := authorEnvFor(noEnv)
		env.Version = ver
		if err := adapterInit(t.Context(), env, []string{"k8s", "--spec", k8sSpec, "--dir", dir}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "adapter_mapping.yaml")) //nolint:gosec // a temp file
		if err != nil {
			t.Fatal(err)
		}
		first, _, _ := strings.Cut(string(b), "\n")
		want := "# yaml-language-server: $schema=https://raw.githubusercontent.com/dhm116/bearing/" + ref + "/gen/jsonschema/bearing.config.v1alpha1.AdapterMapping.schema.bundle.json"
		if first != want {
			t.Errorf("version %q: first line = %q, want %q", ver, first, want)
		}
	}
}

func TestAdapterInitFetchesAURLWithTheTokenFromTheNamedVariableAndRefusesUserinfoAndQuery(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(githubSpec)
	if err != nil {
		t.Fatal(err)
	}
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write(raw)
	}))
	defer srv.Close()
	env := authorEnv{HTTP: srv.Client(), Version: "dev", Getenv: func(k string) string {
		if k == "SPEC_TOKEN" {
			return "tok-spec"
		}
		return ""
	}}
	dir := filepath.Join(t.TempDir(), "gh")
	if err := adapterInit(t.Context(), env, []string{"gh", "--spec", srv.URL + "/spec.json", "--token-env", "SPEC_TOKEN", "--dir", dir}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer tok-spec" {
		t.Errorf("Authorization = %q, want the token from SPEC_TOKEN", auth)
	}
	lock, err := os.ReadFile(filepath.Join(dir, "spec.lock")) //nolint:gosec // a temp file
	if err != nil || !strings.Contains(string(lock), srv.URL+"/spec.json") || strings.Contains(string(lock), "tok-spec") {
		t.Errorf("spec.lock = %q (%v), want the URL and no token", lock, err)
	}
	for _, u := range []string{"https://user:pw-canary@example.test/s.json", "https://example.test/s.json?access_token=pw-canary"} {
		err := adapterInit(t.Context(), env, []string{"gh", "--spec", u, "--dir", filepath.Join(t.TempDir(), "x")}, &bytes.Buffer{})
		if err == nil || strings.Contains(err.Error(), "pw-canary") {
			t.Errorf("init --spec %q = %v, want a refusal that does not echo the secret", u, err)
		}
	}
}

func TestTheDefaultAuthoringClientIsTracedAndHasATimeout(t *testing.T) {
	t.Parallel()
	c := defaultAuthorEnv(noEnv).HTTP
	if _, ok := c.Transport.(*otelhttp.Transport); !ok || c.Timeout <= 0 {
		t.Errorf("default client = transport %T, timeout %v; want otelhttp and a timeout", c.Transport, c.Timeout)
	}
}

func TestAdapterAuthoringLoopCheckThenTestThenUpdateThenAChangeFails(t *testing.T) {
	t.Parallel()
	dir := readyK8s(t)
	if out, err := runAuthor(t, "check", dir); err != nil || !strings.Contains(out, "ok") {
		t.Fatalf("check = %v\n%s", err, out)
	}
	if _, err := runAuthor(t, "test", dir); err == nil || !strings.Contains(err.Error(), "no golden") {
		t.Errorf("test before -update = %v, want it to say there is no golden", err)
	}
	assertFixturesCarryCanaries(t, dir)
	if out, err := runAuthor(t, "test", "-update", dir); err != nil {
		t.Fatalf("test -update = %v\n%s", err, out)
	}
	golden, err := os.ReadFile(filepath.Join(dir, "testdata", "observations.jsonl")) //nolint:gosec // a temp file
	if err != nil || !strings.Contains(string(golden), "kubernetes:deployment/billing/billing-core") {
		t.Fatalf("golden = %q (%v), want the deployment's observation", golden, err)
	}
	testkit.AssertNoLeaks(t, golden, canaries...)
	out, err := runAuthor(t, "test", dir)
	if err != nil {
		t.Fatalf("test against its own golden = %v\n%s", err, out)
	}
	testkit.AssertNoLeaks(t, out, canaries...)

	edit(t, filepath.Join(dir, "fixtures", "deployments.json"), replaceOnce(t, `"replicas":2`, `"replicas":3`))
	edit(t, filepath.Join(dir, "adapter_mapping.yaml"), replaceOnce(t, "        - path: \"metadata.name\"\n          name: name\n        - path: \"metadata.namespace\"\n          name: namespace\n        - path: \"metadata.uid\"\n          name: uid\n      # Unticked: uncomment a field to send it. Only ticked fields leave the process.\n      # A map is listed one key at a time, as in metadata.labels.team.\n      # - path: \"metadata.annotations.KEY\"  # a map: replace KEY with a key to send\n      # - path: \"metadata.creationTimestamp\"\n      #   type: time\n      # - path: \"metadata.labels.KEY\"  # a map: replace KEY with a key to send\n      # - path: \"spec.replicas\"\n      #   type: float\n",
		"        - path: \"metadata.name\"\n          name: name\n        - path: \"spec.replicas\"\n          name: replicas\n          type: float\n"))
	if _, err := runAuthor(t, "test", dir); err == nil || !strings.Contains(err.Error(), "differ") {
		t.Errorf("test after the mapping and a fixture changed = %v, want a difference from the golden", err)
	}
}

func TestAdapterTestWillNotBlessASecretLookingFieldThatCheckRefuses(t *testing.T) {
	t.Parallel()
	dir := readyK8s(t)
	edit(t, filepath.Join(dir, "adapter_mapping.yaml"), replaceOnce(t, "# - path: \"spec.template.spec.containers[].env\"", "  - path: \"spec.template.spec.containers[].env\"\n          type: json"))
	if _, err := runAuthor(t, "check", dir); err == nil {
		t.Error("check passed a secret-looking field with no reason")
	}
	out, err := runAuthor(t, "test", "-update", dir)
	if err == nil || !strings.Contains(out, "needs a reason") {
		t.Errorf("test -update = %v\n%s, want a refusal that asks for a reason", err, out)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "testdata", "observations.jsonl")); statErr == nil {
		t.Error("test -update wrote a golden for a mapping check refuses")
	}
}

func TestAdapterTestExplainNamesFieldsTermsAndDroppedFieldsAndLeaksNoCanary(t *testing.T) {
	t.Parallel()
	dir := readyK8s(t)
	assertFixturesCarryCanaries(t, dir)
	out, err := runAuthor(t, "test", dir, "--explain", "Deployment")
	if err != nil {
		t.Fatalf("test --explain = %v\n%s", err, out)
	}
	for _, want := range []string{"kind io.test.k8s:Deployment", "metadata.name -> io.test.k8s:name", "dropped", "metadata.labels.*", "spec.template.spec.containers.env.value"} {
		if !strings.Contains(out, want) {
			t.Errorf("explanation lacks %q:\n%s", want, out)
		}
	}
	testkit.AssertNoLeaks(t, out, canaries...)
	for _, value := range []string{"billing-core", "registry.test"} {
		if strings.Contains(out, value) {
			t.Errorf("explanation holds the value %q", value)
		}
	}
	if _, err := runAuthor(t, "test", dir, "--explain", "Nope"); err == nil {
		t.Error("--explain of an unknown kind succeeded")
	}
}

func TestAdapterCheckReportsEachProblemAndExitsNonZero(t *testing.T) {
	t.Parallel()
	dir := initK8s(t)
	out, err := runAuthor(t, "check", dir)
	if err == nil || !strings.Contains(out, "TODO") || !strings.Contains(err.Error(), "problem") {
		t.Errorf("check of an init'd directory with TODOs = %v\n%s, want it to fail", err, out)
	}
	if _, err := runAuthor(t, "check", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("check of a missing directory succeeded")
	}
	if _, err := runAuthor(t, "check", "a", "b"); err == nil {
		t.Error("check of two directories succeeded")
	}
}

func TestAdapterInitTakesRepeatedRouteFlagsAndOnlyReadsThoseRoutes(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "gh")
	args := []string{"gh", "--spec", githubSpec, "--dir", dir, "--route", "/orgs/{org}/teams", "--route", "/users"}
	if err := adapterInit(t.Context(), authorEnvFor(noEnv), args, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "adapter_mapping.yaml")) //nolint:gosec // a temp file
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); !strings.Contains(got, "name: Team") || !strings.Contains(got, "name: User") || strings.Contains(got, "name: Repository") {
		t.Errorf("mapping = %s, want Team and User only", got)
	}
	var routes listFlag
	if err := routes.Set("/a"); err != nil || routes.String() != "/a" {
		t.Errorf("listFlag = %v, %v", routes, err)
	}
}

func TestAdapterAuthoringCommandsRefuseBadArgumentsAndAnswerHelp(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"init"},
		{"init", "a", "b", "--spec", k8sSpec},
		{"init", "x", "--spec", k8sSpec, "--nope"},
		{"check", "--nope"},
		{"test", "--nope"},
		{"test", "a", "b"},
		{"test", "-update", "--explain", "X"},
	} {
		if _, err := runAuthor(t, args...); !errors.Is(err, errUsage) {
			t.Errorf("adapter %v = %v, want a usage error", args, err)
		}
	}
	for _, sub := range []string{"init", "check", "test"} {
		if _, err := runAuthor(t, sub, "-h"); err != nil {
			t.Errorf("adapter %s -h = %v, want none", sub, err)
		}
	}
	if _, err := runAuthor(t, "check", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("check of a missing directory succeeded")
	}
	if _, err := runAuthor(t, "test", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("test of a missing directory succeeded")
	}
}

func TestLineDiffShowsTheFirstDifferencesOnly(t *testing.T) {
	t.Parallel()
	if lineDiff("a\nb\n", "a\nb\n") != "" {
		t.Error("equal text differs")
	}
	var want, got strings.Builder
	for i := range 30 {
		want.WriteString("w" + strconv.Itoa(i) + "\n")
		got.WriteString("g" + strconv.Itoa(i) + "\n")
	}
	d := lineDiff(want.String(), got.String())
	if !strings.Contains(d, "line 1\n- w0\n+ g0") || !strings.Contains(d, "and more") || strings.Contains(d, "w29") {
		t.Errorf("diff = %s, want the first ten differences and a note", d)
	}
	if d := lineDiff("a\n", "a\nb\n"); !strings.Contains(d, "+ b") {
		t.Errorf("diff of an added line = %q", d)
	}
}

func TestAdapterTestExplainShowsRelationsAndMiddlewareFields(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "gh")
	if err := adapterInit(t.Context(), authorEnvFor(noEnv), []string{"gh", "--spec", githubSpec, "--dir", dir}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	edit(t, filepath.Join(dir, "adapter_mapping.yaml"), replaceOnce(t, "      references:\n", "      references:\n        - name: depends_on\n          target_kind: User\n"))
	fixture(t, dir, "config.json", map[string]any{"params": map[string]any{"org": "acme"}})
	fixture(t, dir, "users.json", map[string]any{"path": "/users", "query": "per_page=100", "body": []any{map[string]any{"id": 7, "login": "ada"}}})
	fixture(t, dir, "teams.json", map[string]any{"path": "/orgs/acme/teams", "query": "per_page=100", "body": []any{}})
	fixture(t, dir, "repos.json", map[string]any{"path": "/orgs/acme/repos", "query": "per_page=100", "body": []any{map[string]any{"id": 1, "name": "p", "owner": map[string]any{"id": 7}}}})
	out, err := runAuthor(t, "test", dir, "--explain", "Repository")
	if err != nil {
		t.Fatalf("explain = %v\n%s", err, out)
	}
	for _, want := range []string{"relations (path -> term, target):", "owner -> com.github:owner to com.github:User (embedded)", "(declared for middleware)", "dropped, not listed"} {
		if !strings.Contains(out, want) {
			t.Errorf("explanation lacks %q:\n%s", want, out)
		}
	}
}

func TestAdapterInitFailsOnASpecItCannotReadOrUse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	notObject := filepath.Join(dir, "array.json")
	if err := os.WriteFile(notObject, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{filepath.Join(dir, "missing.json"), notObject} {
		if err := adapterInit(t.Context(), authorEnvFor(noEnv), []string{"x", "--spec", src, "--dir", filepath.Join(dir, "out")}, &bytes.Buffer{}); err == nil {
			t.Errorf("init --spec %s succeeded", src)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "out")); err == nil {
		t.Error("a failed init left a directory behind")
	}
}

func TestAdapterTestWritesItsStatusToStderrAndRefusesZeroObservations(t *testing.T) {
	t.Parallel()
	dir := readyK8s(t)
	var out, errOut bytes.Buffer
	if err := adapterTest(t.Context(), []string{"-update", dir}, &out, &errOut); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "wrote ") || !strings.Contains(errOut.String(), "wrote ") {
		t.Errorf("stdout = %q, stderr = %q; want the status line on stderr only, so stdout stays the JSON lines", out.String(), errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if err := adapterTest(t.Context(), []string{dir}, &out, &errOut); err != nil || !strings.Contains(errOut.String(), "match") || strings.Contains(out.String(), "match") {
		t.Errorf("a matching run = %v, stdout %q, stderr %q", err, out.String(), errOut.String())
	}
	// Fixtures that answer with no items give no observations: no golden, no match.
	fixture(t, dir, "namespaces.json", map[string]any{"path": "/api/v1/namespaces", "query": "limit=100", "body": map[string]any{"metadata": map[string]any{}, "items": []any{}}})
	os.Remove(filepath.Join(dir, "testdata", "observations.jsonl")) //nolint:errcheck // a temp file
	for _, args := range [][]string{{"-update", dir}, {dir}} {
		if err := adapterTest(t.Context(), args, &out, &errOut); err == nil || !strings.Contains(err.Error(), "no observations: check the fixtures") {
			t.Errorf("adapter test %v with no observations = %v, want the refusal", args, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "testdata", "observations.jsonl")); err == nil {
		t.Error("-update wrote a vacuous golden")
	}
}

func TestAdapterCommandsPrintTheirFlagDefaultsForHelp(t *testing.T) {
	t.Parallel()
	for sub, want := range map[string][]string{"init": {"-spec", "-token-env", "-route"}, "check": {"usage:", "current directory"}, "test": {"-update", "-explain"}} {
		out, err := runAuthor(t, sub, "-h")
		if err != nil {
			t.Errorf("adapter %s -h = %v", sub, err)
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("adapter %s -h printed %q, want %q", sub, out, w)
			}
		}
	}
}

func TestAdapterInitRefusesAGoKeywordPackageAndLeavesNothingBehindOnAWriteError(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	if err := adapterInit(t.Context(), authorEnvFor(noEnv), []string{"func", "--spec", k8sSpec, "--dir", filepath.Join(t.TempDir(), "f"), "--middleware"}, &out); err == nil || !strings.Contains(err.Error(), "keyword") {
		t.Errorf("init func --middleware = %v, want a keyword refusal", err)
	}
	dir := filepath.Join(t.TempDir(), "k8s")
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // a temp directory
		t.Fatal(err)
	}
	// testdata is a file, so the third write fails after the first three succeed.
	if err := os.WriteFile(filepath.Join(dir, "testdata"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := adapterInit(t.Context(), authorEnvFor(noEnv), []string{"k8s", "--spec", k8sSpec, "--dir", dir}, &out)
	if err == nil || !strings.HasPrefix(err.Error(), "adapter init: write "+filepath.Join(dir, "testdata")) {
		t.Errorf("init = %v, want an error naming the failed write", err)
	}
	for _, name := range []string{"adapter_mapping.yaml", "spec.lock", "spec.json", "fixtures"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("a failed init left %s behind", name)
		}
	}
	if fi, err := os.Stat(filepath.Join(dir, "testdata")); err != nil || !fi.Mode().IsRegular() {
		t.Errorf("the author's own testdata file did not survive the failed init: %v", err)
	}
}
