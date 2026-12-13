package spec_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"bearing.example/adapters/openapi/spec"
)

var update = flag.Bool("update", false, "rewrite the golden files")

const schemaURL = "https://example.test/schema.json"

func initFrom(t *testing.T, fixture, source string, routes ...string) *spec.Draft {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", fixture+".json")) //nolint:gosec // a test fixture
	if err != nil {
		t.Fatal(err)
	}
	d, err := spec.Init(raw, spec.InitOptions{Name: fixture, Source: source, Routes: routes, SchemaURL: schemaURL})
	if err != nil {
		t.Fatalf("Init(%s): %v", fixture, err)
	}
	return d
}

// golden compares got with testdata/init/<dir>/<name>, or rewrites it with -update.
func golden(t *testing.T, dir, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", "init", dir, name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // a test fixture directory
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil { //nolint:gosec // a golden file
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path) //nolint:gosec // a golden file
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Errorf("%s differs from its golden; run go test ./adapters/openapi/spec -update and read the diff\n--- got\n%s", path, got)
	}
}

func TestInitWritesAMappingSpecAndLockForTheTrimmedFixtures(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]string{"k8s": "testdata/k8s.json", "github": "https://example.test/github.json"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := initFrom(t, name, source)
			golden(t, name, "adapter_mapping.yaml", d.Mapping)
			golden(t, name, "spec.json", d.Spec)
			golden(t, name, "spec.lock", d.Lock)
		})
	}
}

// mappingDoc is the part of a mapping the tests read.
type mappingDoc struct {
	Spec struct {
		Namespace string `yaml:"namespace"`
		Kinds     []struct {
			Name   string `yaml:"name"`
			Routes []struct {
				Path   string `yaml:"path"`
				Items  string `yaml:"items"`
				Params []struct {
					Name     string `yaml:"name"`
					FromKind string `yaml:"from_kind"`
					Config   string `yaml:"config"`
					Field    string `yaml:"field"`
				} `yaml:"params"`
				Paging struct {
					Style, Next, Param string
					SizeParam          string `yaml:"size_param"`
				} `yaml:"paging"`
			} `yaml:"routes"`
			Key struct {
				Parts []struct {
					Field string `yaml:"field"`
				} `yaml:"parts"`
			} `yaml:"key"`
			Fields []struct {
				Path string `yaml:"path"`
				Name string `yaml:"name"`
			} `yaml:"fields"`
			References []struct {
				Name   string `yaml:"name"`
				Field  string `yaml:"field"`
				Target string `yaml:"target_kind"`
				Style  string `yaml:"style"`
			} `yaml:"references"`
		} `yaml:"kinds"`
	} `yaml:"spec"`
}

func decode(t *testing.T, d *spec.Draft) mappingDoc {
	t.Helper()
	var m mappingDoc
	if err := yaml.Unmarshal(d.Mapping, &m); err != nil {
		t.Fatalf("the mapping init wrote does not parse: %v\n%s", err, d.Mapping)
	}
	return m
}

func TestInitTicksOnlyIdentityFieldsAndFlagsSecretLookingOnes(t *testing.T) {
	t.Parallel()
	want := map[string]map[string][]string{
		"github": {"Repository": {"full_name", "id", "name"}, "Team": {"id", "name", "slug"}, "User": {"id", "login"}},
		"k8s":    {"Namespace": {"metadata.name", "metadata.namespace", "metadata.uid"}, "Deployment": {"metadata.name", "metadata.namespace", "metadata.uid"}},
	}
	for fixture, kinds := range want {
		d := initFrom(t, fixture, "testdata/"+fixture+".json")
		m := decode(t, d)
		if len(m.Spec.Kinds) != len(kinds) {
			t.Errorf("%s: kinds = %d, want %d", fixture, len(m.Spec.Kinds), len(kinds))
		}
		for _, k := range m.Spec.Kinds {
			var got []string
			for _, f := range k.Fields {
				got = append(got, f.Path)
			}
			slices.Sort(got)
			if !slices.Equal(got, kinds[k.Name]) {
				t.Errorf("%s %s ticked fields = %v, want only identity fields %v", fixture, k.Name, got, kinds[k.Name])
			}
		}
	}
	gh := string(initFrom(t, "github", "testdata/github.json").Mapping)
	for _, flagged := range []string{`webhookSecret`, `x-api-key`} {
		if !strings.Contains(gh, "# SECRET-LOOKING, sending it needs a reason you write:\n      # - path: \""+flagged+"\"") {
			t.Errorf("github mapping does not flag %s as secret-looking and unticked:\n%s", flagged, gh)
		}
	}
	k8s := string(initFrom(t, "k8s", "testdata/k8s.json").Mapping)
	for _, flagged := range []string{`containers[].env`, `containers[].args`} {
		if !strings.Contains(k8s, "SECRET-LOOKING") || !strings.Contains(k8s, "# - path: \"spec.template.spec."+flagged+"\"") {
			t.Errorf("k8s mapping does not flag %s", flagged)
		}
	}
}

func TestInitNeverWritesAReasonAndLeavesTODOForWhatItCannotGuess(t *testing.T) {
	t.Parallel()
	for _, fixture := range []string{"k8s", "github"} {
		d := initFrom(t, fixture, "testdata/"+fixture+".json")
		if bytes.Contains(d.Mapping, []byte("reason:")) {
			t.Errorf("%s: init wrote a reason:\n%s", fixture, d.Mapping)
		}
	}
	k8s := decode(t, initFrom(t, "k8s", "testdata/k8s.json"))
	if k8s.Spec.Namespace != "TODO" {
		t.Errorf("k8s namespace = %q, want TODO: the spec names no server to guess it from", k8s.Spec.Namespace)
	}
	if gh := decode(t, initFrom(t, "github", "testdata/github.json")); gh.Spec.Namespace != "com.github" {
		t.Errorf("github namespace = %q, want com.github from the server URL", gh.Spec.Namespace)
	}
}

func TestInitNamesTheSchemaOnTheFirstLine(t *testing.T) {
	t.Parallel()
	d := initFrom(t, "github", "testdata/github.json")
	first, _, _ := strings.Cut(string(d.Mapping), "\n")
	if first != "# yaml-language-server: $schema="+schemaURL {
		t.Errorf("first line = %q, want it to name the schema", first)
	}
}

func TestInitGuessesRoutesKeysParametersPagingAndReferences(t *testing.T) {
	t.Parallel()
	k8s := decode(t, initFrom(t, "k8s", "testdata/k8s.json"))
	var names []string
	for _, k := range k8s.Spec.Kinds {
		names = append(names, k.Name)
	}
	if !slices.Equal(names, []string{"Namespace", "Deployment"}) {
		t.Errorf("k8s kinds = %v, want Namespace then Deployment: payload kinds left out, providers first", names)
	}
	dep := k8s.Spec.Kinds[1]
	r := dep.Routes[0]
	if r.Path != "/apis/apps/v1/namespaces/{namespace}/deployments" || r.Items != "items" ||
		len(r.Params) != 1 || r.Params[0].FromKind != "Namespace" || r.Params[0].Field != "metadata.name" {
		t.Errorf("deployment route = %+v, want its namespace parameter taken from the Namespace kind's names", r)
	}
	if r.Paging.Style != "token" || r.Paging.Next != "metadata.continue" || r.Paging.Param != "continue" || r.Paging.SizeParam != "limit" {
		t.Errorf("deployment paging = %+v, want a continue token", r.Paging)
	}
	if len(dep.Key.Parts) != 2 || dep.Key.Parts[0].Field != "metadata.namespace" || dep.Key.Parts[1].Field != "metadata.name" {
		t.Errorf("deployment key = %+v, want namespace and name", dep.Key.Parts)
	}

	gh := decode(t, initFrom(t, "github", "testdata/github.json"))
	repo := gh.Spec.Kinds[0]
	if repo.Name != "Repository" || len(gh.Spec.Kinds) != 3 {
		t.Errorf("github kinds = %v, want Repository, Team and User: minimal-repository is a view of Repository, and a single-item route is not a list", gh.Spec.Kinds)
	}
	if p := repo.Routes[0]; p.Paging.Style != "link_header" || p.Paging.SizeParam != "per_page" || p.Params[0].Config != "org" {
		t.Errorf("repository route = %+v, want Link header paging and an org taken from the Source's settings", p)
	}
	if len(repo.References) != 1 || repo.References[0].Field != "owner" || repo.References[0].Target != "User" {
		t.Errorf("repository references = %+v, want owner pointing at User", repo.References)
	}
}

func TestInitLeavesOutKindsThatHoldStoredPayloads(t *testing.T) {
	t.Parallel()
	d := initFrom(t, "k8s", "testdata/k8s.json")
	notes := strings.Join(d.Notes, "\n")
	for _, kind := range []string{"Secret", "ConfigMap"} {
		if !strings.Contains(notes, "left out "+kind) || strings.Contains(string(d.Mapping), "name: "+kind) {
			t.Errorf("%s was not left out and noted:\n%s", kind, notes)
		}
	}
}

func TestInitTrimsTheSpecToTheRoutesItReadsAndLocksItsSum(t *testing.T) {
	t.Parallel()
	d := initFrom(t, "k8s", "testdata/k8s.json")
	var trimmed struct {
		Paths       map[string]map[string]any `json:"paths"`
		Definitions map[string]any            `json:"definitions"`
	}
	if err := json.Unmarshal(d.Spec, &trimmed); err != nil {
		t.Fatal(err)
	}
	if len(trimmed.Paths) != 2 || trimmed.Paths["/apis/apps/v1/namespaces/{namespace}/deployments"]["get"] == nil {
		t.Errorf("trimmed paths = %v, want the two list routes read", trimmed.Paths)
	}
	for p, ops := range trimmed.Paths {
		if len(ops) != 1 {
			t.Errorf("%s keeps %d operations, want its GET only", p, len(ops))
		}
	}
	for name := range trimmed.Definitions {
		if strings.Contains(name, "Secret") || strings.Contains(name, "ConfigMap") {
			t.Errorf("the trimmed spec keeps %s, which no route read needs", name)
		}
	}
	if trimmed.Definitions["io.k8s.api.core.v1.Container"] == nil {
		t.Error("the trimmed spec lost a definition a kept route references")
	}
	sum := sha256.Sum256(d.Spec)
	if !strings.Contains(string(d.Lock), "sha256: "+hex.EncodeToString(sum[:])) {
		t.Errorf("spec.lock %q does not hold the sha256 of the spec.json written", d.Lock)
	}
}

func TestInitReadsOnlyTheRoutesNamedAndFailsWithNoListRoute(t *testing.T) {
	t.Parallel()
	d := initFrom(t, "github", "testdata/github.json", "/orgs/{org}/teams")
	if m := decode(t, d); len(m.Spec.Kinds) != 1 || m.Spec.Kinds[0].Name != "Team" {
		t.Errorf("kinds = %+v, want only Team", m.Spec.Kinds)
	}
	raw, err := os.ReadFile("testdata/github.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := spec.Init(raw, spec.InitOptions{Name: "x", Routes: []string{"/nope"}}); err == nil {
		t.Error("Init with a route the spec lacks = nil, want an error")
	}
	if _, err := spec.Init([]byte(`[]`), spec.InitOptions{Name: "x"}); err == nil {
		t.Error("Init of a spec that is not an object = nil, want an error")
	}
}

func TestInitDoesNotPutAQueryOrUserinfoInTheLock(t *testing.T) {
	t.Parallel()
	d := initFrom(t, "github", "https://u:pw-canary@example.test/spec.json?token=pw-canary")
	if strings.Contains(string(d.Lock), "pw-canary") {
		t.Errorf("spec.lock holds a credential: %s", d.Lock)
	}
}

func TestInitRefusesAPathParameterThatWouldInjectYAMLAndWritesNoReasonOrPOST(t *testing.T) {
	t.Parallel()
	const injected = `{"openapi":"3.0.0","servers":[{"url":"https://api.example.org"}],"paths":{
	  "/x/{x\nmethod: post\nreason: y}/items": {"get": {"responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "array", "items": {"properties": {"id": {"type": "string"}}}}}}}}}},
	  "/things": {"get": {"responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "array", "items": {"properties": {"id": {"type": "string"}}}}}}}}}}
	}}`
	d, err := spec.Init([]byte(injected), spec.InitOptions{Name: "inj"})
	if err != nil {
		t.Fatal(err)
	}
	text := string(d.Mapping)
	for _, bad := range []string{"reason:", "method:", "post", "POST"} {
		if strings.Contains(text, bad) {
			t.Errorf("the mapping holds %q, which a spec's path parameter injected:\n%s", bad, text)
		}
	}
	if m := decode(t, d); len(m.Spec.Kinds) != 1 || m.Spec.Kinds[0].Name != "Thing" {
		t.Errorf("kinds = %+v, want only the plain route", m.Spec.Kinds)
	}
	notes := strings.Join(d.Notes, "\n")
	if !strings.Contains(notes, `left out the route "/x/{x\nmethod: post\nreason: y}/items"`) {
		t.Errorf("notes = %q, want the odd route named with %%q, on one line", notes)
	}
}

func TestInitDoesNotGuessKeyAsAnIdentity(t *testing.T) {
	t.Parallel()
	const keys = `{"openapi":"3.0.0","paths":{"/v1/keys": {"get": {"responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "array", "items": {"properties": {"key": {"type": "string"}}}}}}}}}}}}`
	d, err := spec.Init([]byte(keys), spec.InitOptions{Name: "keys"})
	if err != nil {
		t.Fatal(err)
	}
	if m := decode(t, d); len(m.Spec.Kinds[0].Fields) != 0 || m.Spec.Kinds[0].Key.Parts[0].Field != "TODO" {
		t.Errorf("mapping = %+v, want no ticked field and a TODO key: key is key material here\n%s", m.Spec.Kinds[0], d.Mapping)
	}
}

func TestInitRecordsAFileSourceByItsBaseNameAndCommentsAGuessedNamespace(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/github.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := spec.Init(raw, spec.InitOptions{Name: "gh", Source: "/home/someone/private/github.json"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(d.Lock), "someone") || !strings.Contains(string(d.Lock), `source: "github.json"`) {
		t.Errorf("spec.lock = %q, want the file's base name only", d.Lock)
	}
	if !strings.Contains(string(d.Mapping), "# Guessed from the spec's server; use a domain you own.") {
		t.Error("the guessed namespace has no comment")
	}
}

func TestParseDocPointsAYAMLSpecToYq(t *testing.T) {
	t.Parallel()
	if _, err := spec.ParseDoc([]byte("openapi: 3.0.0\n")); err == nil || !strings.Contains(err.Error(), "yq -o=json") {
		t.Errorf("ParseDoc(YAML) = %v, want a pointer to yq -o=json", err)
	}
}
