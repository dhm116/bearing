package openapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bearing.example/internal/testkit"
	"bearing.example/pkg/model"
)

// canaries are the fake secrets the fixtures carry. A test asserts each is
// there, so a leak check that finds nothing is not a check that looks at
// nothing.
var (
	canaryEnv   = testkit.Canary("env:DB_PASSWORD")
	canaryArg   = testkit.Canary("arg:--token")
	canaryLabel = testkit.Canary("label:cost-center")
	allCanaries = []string{canaryEnv, canaryArg, canaryLabel}
)

func writeFixture(t *testing.T, dir, name string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "fixtures"), 0o755); err != nil { //nolint:gosec // a temp directory
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fixtures", name), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func deployment(name, ns string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": name, "namespace": ns, "uid": "uid-" + name, "labels": map[string]any{"team": ns, "cost-center": canaryLabel}},
		"spec": map[string]any{"replicas": 2, "template": map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{
				"name": "app", "image": "registry.test/" + name + ":1",
				"env":  []any{map[string]any{"name": "DB_PASSWORD", "value": canaryEnv}},
				"args": []any{"--token=" + canaryArg},
			}},
		}}},
	}
}

// k8sDir is a directory made by init from the trimmed Kubernetes spec, with
// its TODOs filled in, replicas and the team label ticked, and fixtures that
// carry the canaries.
func k8sDir(t *testing.T) string {
	t.Helper()
	dir := initDir(t, "k8s", func(s string) string {
		s = strings.NewReplacer("namespace: TODO", "namespace: io.test.k8s", "key_namespace: TODO", "key_namespace: kubernetes").Replace(s)
		marker := "        - path: \"metadata.uid\"\n          name: uid\n"
		i := strings.LastIndex(s, marker)
		if i < 0 {
			t.Fatalf("no deployment uid field to extend:\n%s", s)
		}
		i += len(marker)
		return s[:i] + "        - path: \"spec.replicas\"\n          name: replicas\n          type: float\n        - path: \"metadata.labels.team\"\n          name: team\n" + s[i:]
	})
	writeFixture(t, dir, "namespaces-1.json", map[string]any{"path": "/api/v1/namespaces", "query": "limit=100", "body": map[string]any{
		"metadata": map[string]any{"continue": "page2"},
		"items":    []any{map[string]any{"metadata": map[string]any{"name": "billing", "uid": "u-b"}}},
	}})
	writeFixture(t, dir, "namespaces-2.json", map[string]any{"path": "/api/v1/namespaces", "query": "limit=100&continue=page2", "body": map[string]any{
		"metadata": map[string]any{},
		"items":    []any{map[string]any{"metadata": map[string]any{"name": "payments", "uid": "u-p"}}},
	}})
	writeFixture(t, dir, "deployments-billing.json", map[string]any{"path": "/apis/apps/v1/namespaces/billing/deployments", "query": "limit=100", "body": map[string]any{"items": []any{deployment("billing-core", "billing")}}})
	writeFixture(t, dir, "deployments-payments.json", map[string]any{"path": "/apis/apps/v1/namespaces/payments/deployments", "query": "limit=100", "body": map[string]any{"items": []any{deployment("payments-api", "payments")}}})
	return dir
}

func encode(t *testing.T, r *Replayed) string {
	t.Helper()
	var b strings.Builder
	for _, o := range r.Observations {
		j, err := model.EncodeJSON(o)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(j)
		b.WriteByte('\n')
	}
	return b.String()
}

func TestReplayReadsFixturesThroughTheEngineWithNoNetworkAndFollowsPaging(t *testing.T) { //nolint:paralleltest // it swaps the process's default transport
	old := http.DefaultTransport
	http.DefaultTransport = refuseAll{t}
	defer func() { http.DefaultTransport = old }()
	dir := k8sDir(t)
	r, err := Replay(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	got := encode(t, r)
	for _, want := range []string{"kubernetes:namespace/billing", "kubernetes:namespace/payments", "kubernetes:deployment/billing/billing-core", "kubernetes:deployment/payments/payments-api", `"io.test.k8s:replicas":2`, `"io.test.k8s:team":"billing"`} {
		if !strings.Contains(got, want) {
			t.Errorf("the replay does not hold %s:\n%s", want, got)
		}
	}
	if n := len(r.Observations); n != 4 {
		t.Errorf("observations = %d, want 4 (two namespaces over two pages, two deployments)", n)
	}
	again, err := Replay(t.Context(), dir)
	if err != nil || encode(t, again) != got {
		t.Errorf("a second replay differs (err %v): replays must be deterministic for a golden", err)
	}
}

func TestReplayOutputAndExplanationLeakNoCanaryAndTheFixturesCarryEachOne(t *testing.T) {
	t.Parallel()
	dir := k8sDir(t)
	raw := ""
	entries, err := os.ReadDir(filepath.Join(dir, "fixtures"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, "fixtures", e.Name())) //nolint:gosec // a temp file
		if err != nil {
			t.Fatal(err)
		}
		raw += string(b)
	}
	for _, c := range allCanaries {
		if !strings.Contains(raw, c) {
			t.Fatalf("the fixtures do not carry canary %q, so a clean result proves nothing", c)
		}
	}
	r, err := Replay(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	testkit.AssertNoLeaks(t, encode(t, r), allCanaries...)
	e, err := r.Explain("Deployment")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	testkit.AssertNoLeaks(t, b, allCanaries...)
}

func TestReplayLeakCheckFailsWhenTheMappingListsASecretWithAReason(t *testing.T) {
	t.Parallel()
	dir := k8sDir(t)
	m, err := os.ReadFile(filepath.Join(dir, "adapter_mapping.yaml")) //nolint:gosec // a temp file
	if err != nil {
		t.Fatal(err)
	}
	marker := "        - path: \"metadata.labels.team\"\n          name: team\n"
	edited := strings.Replace(string(m), marker, marker+"        - path: \"metadata.labels.cost-center\"\n          name: cost_center\n", 1)
	if edited == string(m) {
		t.Fatal("the edit missed")
	}
	if err := os.WriteFile(filepath.Join(dir, "adapter_mapping.yaml"), []byte(edited), 0o600); err != nil { //nolint:gosec // a temp file
		t.Fatal(err)
	}
	r, err := Replay(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if leaks := testkit.FindLeaks(encode(t, r), allCanaries...); len(leaks) == 0 {
		t.Error("a mapping that lists the cost-center label sent no canary: the leak check cannot fail")
	}
}

func TestExplainNamesEachFieldsTermAndEachDroppedFieldNeverAValue(t *testing.T) {
	t.Parallel()
	r, err := Replay(t.Context(), k8sDir(t))
	if err != nil {
		t.Fatal(err)
	}
	e, err := r.Explain("io.test.k8s:Deployment")
	if err != nil {
		t.Fatal(err)
	}
	terms := map[string]string{}
	for _, f := range e.Fields {
		terms[f.Path] = f.Term
	}
	for path, term := range map[string]string{"metadata.name": "io.test.k8s:name", "spec.replicas": "io.test.k8s:replicas", "metadata.labels.team": "io.test.k8s:team"} {
		if terms[path] != term {
			t.Errorf("field %s -> %q, want %q (fields: %v)", path, terms[path], term, terms)
		}
	}
	dropped := map[string]int{}
	for _, d := range e.Dropped {
		dropped[d.Label] = d.Count
	}
	for _, label := range []string{"metadata.labels.*", "spec.template.spec.containers.env.value", "spec.template.spec.containers.args"} {
		if dropped[label] == 0 {
			t.Errorf("dropped = %v, want %s counted", dropped, label)
		}
	}
	if e.Observations != 2 || !strings.HasPrefix(e.Key, "kubernetes:deployment/") {
		t.Errorf("explanation = %+v, want 2 observations and the deployment key", e)
	}
	if _, err := r.Explain("Nope"); err == nil || !strings.Contains(err.Error(), "Deployment") {
		t.Errorf("Explain(Nope) = %v, want an error listing the kinds", err)
	}
}

func TestReplayNamesTheRequestThatHasNoFixtureWithoutItsQueryValues(t *testing.T) {
	t.Parallel()
	dir := k8sDir(t)
	if err := os.Remove(filepath.Join(dir, "fixtures", "namespaces-2.json")); err != nil {
		t.Fatal(err)
	}
	_, err := Replay(t.Context(), dir)
	if err == nil || !strings.Contains(err.Error(), "no fixture for GET /api/v1/namespaces with query continue,limit") || strings.Contains(err.Error(), "page2") {
		t.Errorf("Replay = %v, want the missing request named by its query's names only", err)
	}
}

func TestReplayRefusesAFixtureWithAnUnknownFieldOrNoFixtures(t *testing.T) {
	t.Parallel()
	dir := k8sDir(t)
	writeFixture(t, dir, "bad.json", map[string]any{"path": "/x", "body": map[string]any{}, "stauts": 200})
	if _, err := Replay(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "bad.json") {
		t.Errorf("Replay with a misspelled fixture field = %v, want an error naming the file", err)
	}
	empty := initDir(t, "github", nil)
	if err := os.Mkdir(filepath.Join(empty, "fixtures"), 0o755); err != nil { //nolint:gosec // a temp directory
		t.Fatal(err)
	}
	if _, err := Replay(t.Context(), empty); err == nil || !strings.Contains(err.Error(), "no *.json") {
		t.Errorf("Replay with no fixtures = %v, want an error", err)
	}
}

// githubDir is a directory made by init from the trimmed GitHub-shaped spec,
// with Link-header paging and an owner object that carries its User's key.
func githubDir(t *testing.T) string {
	t.Helper()
	dir := initDir(t, "github", nil)
	writeFixture(t, dir, "config.json", map[string]any{"params": map[string]any{"org": "acme"}})
	writeFixture(t, dir, "users.json", map[string]any{"path": "/users", "query": "per_page=100", "body": []any{map[string]any{"id": 7, "login": "ada"}}})
	writeFixture(t, dir, "teams.json", map[string]any{"path": "/orgs/acme/teams", "query": "per_page=100", "body": []any{map[string]any{"id": 3, "slug": "core", "name": "Core"}}})
	owner := map[string]any{"id": 7, "login": "ada"}
	writeFixture(t, dir, "repos-1.json", map[string]any{
		"path": "/orgs/acme/repos", "query": "per_page=100",
		"headers": map[string]string{"Link": `<` + ReplayBaseURL + `/orgs/acme/repos?page=2&per_page=100>; rel="next"`},
		"body":    []any{map[string]any{"id": 1, "name": "payments", "full_name": "acme/payments", "owner": owner, "webhookSecret": canaryEnv}},
	})
	writeFixture(t, dir, "repos-2.json", map[string]any{
		"path": "/orgs/acme/repos", "query": "page=2&per_page=100",
		"body": []any{map[string]any{"id": 2, "name": "ledger", "full_name": "acme/ledger", "owner": owner}},
	})
	return dir
}

func TestReplayFollowsALinkHeaderAndAssertsAnEmbeddedReferenceAndExplainsIt(t *testing.T) {
	t.Parallel()
	r, err := Replay(t.Context(), githubDir(t))
	if err != nil {
		t.Fatal(err)
	}
	got := encode(t, r)
	for _, want := range []string{"github:repository/acme/1", "github:repository/acme/2", "github:user/7", "github:team/acme/3", `"com.github:owner"`} {
		if !strings.Contains(got, want) {
			t.Errorf("the replay does not hold %s:\n%s", want, got)
		}
	}
	testkit.AssertNoLeaks(t, got, canaryEnv)
	e, err := r.Explain("Repository")
	if err != nil {
		t.Fatal(err)
	}
	if len(e.Relations) != 1 || e.Relations[0].Path != "owner" || e.Relations[0].Style != "embedded" || e.Relations[0].Target != "com.github:User" {
		t.Errorf("relations = %+v, want owner pointing at User, embedded", e.Relations)
	}
	if e.Key != "github:repository/<params.org>/id" {
		t.Errorf("key = %q, want the key rule written with its field", e.Key)
	}
}

func TestReplayStopsAtALinkToAnotherOriginAndSaysAPageWasRefused(t *testing.T) {
	t.Parallel()
	dir := githubDir(t)
	writeFixture(t, dir, "repos-1.json", map[string]any{
		"path": "/orgs/acme/repos", "query": "per_page=100",
		"headers": map[string]string{"Link": `<https://elsewhere.invalid/orgs/acme/repos?page=2>; rel="next"`},
		"body":    []any{},
	})
	r, err := Replay(t.Context(), dir)
	if err != nil {
		t.Fatalf("Replay = %v, want the stopped kind to be reported by the sync's completeness", err)
	}
	if got := encode(t, r); strings.Contains(got, "github:repository/acme/2") {
		t.Error("the replay followed a Link to another origin")
	}
}

func TestLoadFixturesRefusesBadFilesWithTheirNames(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"two.json":      `{"path":"/a","body":{}} {"path":"/b","body":{}}`,
		"nobody.json":   `{"path":"/a"}`,
		"relative.json": `{"path":"a","body":{}}`,
		"config.json":   `{"params":3}`,
	} {
		dir := githubDir(t)
		if err := os.WriteFile(filepath.Join(dir, "fixtures", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Replay(t.Context(), dir); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("Replay with a bad %s = %v, want an error naming it", name, err)
		}
	}
	noDir := initDir(t, "github", nil)
	if _, err := Replay(t.Context(), noDir); err == nil || strings.Contains(err.Error(), noDir) {
		t.Errorf("Replay with no fixtures directory = %v, want an error that does not repeat the path twice over", err)
	}
	if got := canonQuery("b=2&a=1"); got != "a=1&b=2" {
		t.Errorf("canonQuery = %q, want sorted", got)
	}
	if got := canonQuery("%zz"); got != "%zz" {
		t.Errorf("canonQuery of a bad query = %q, want it unchanged", got)
	}
}
