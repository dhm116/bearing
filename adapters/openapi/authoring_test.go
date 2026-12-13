package openapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bearing.example/adapters/openapi/spec"
)

// writeDir writes an adapter directory whose lock matches spec.json.
func writeDirFrom(t *testing.T, mapping, specJSON string) string {
	t.Helper()
	return adapterDir(t, mapping, specJSON)
}

func fixtureSpec(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("spec", "testdata", name+".json")) //nolint:gosec // a test fixture
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// initDir writes what `init` guesses from a trimmed spec fixture into a new
// directory, with edit applied to the mapping first.
func initDir(t *testing.T, fixture string, edit func(string) string) string {
	t.Helper()
	d, err := spec.Init([]byte(fixtureSpec(t, fixture)), spec.InitOptions{Name: fixture, Source: "https://example.test/" + fixture + ".json"})
	if err != nil {
		t.Fatal(err)
	}
	mapping := string(d.Mapping)
	if edit != nil {
		mapping = edit(mapping)
	}
	dir := t.TempDir()
	for name, body := range map[string]string{spec.MappingFile: mapping, spec.LockFile: string(d.Lock), spec.SpecFile: string(d.Spec)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func findings(t *testing.T, dir string) string {
	t.Helper()
	fs, err := Check(dir)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	var b strings.Builder
	for _, f := range fs {
		b.WriteString(f.String() + "\n")
	}
	return b.String()
}

// ghMapping is a mapping for the GitHub-shaped fixture: a repository kind with
// the given extra fields, and any replacement of its route.
func ghMapping(route string, fields ...string) string {
	if route == "" {
		route = "- path: /orgs/{org}/repos\n          params: [{name: org, config: org}]"
	}
	return `apiVersion: bearing/v1alpha1
kind: AdapterMapping
metadata: {name: t}
spec:
  namespace: com.test.gh
  version: 0.1.0
  key_namespace: gh
  kinds:
    - name: Repository
      routes:
        ` + route + `
      key: {key_type: repository, parts: [{field: full_name}]}
      fields:
        - {path: full_name}
` + strings.Join(fields, "\n") + "\n"
}

func TestCheckPassesWhatInitWroteForASpecWithAServerAndFailsWhereInitLeftATODO(t *testing.T) {
	t.Parallel()
	if got := findings(t, initDir(t, "github", nil)); got != "" {
		t.Errorf("check of init's github output = %q, want none", got)
	}
	got := findings(t, initDir(t, "k8s", nil))
	if !strings.Contains(got, "TODO") {
		t.Errorf("check of init's k8s output = %q, want it to fail on the namespace TODO", got)
	}
	fixed := initDir(t, "k8s", func(s string) string {
		return strings.NewReplacer("namespace: TODO", "namespace: io.test.k8s", "key_namespace: TODO", "key_namespace: kubernetes").Replace(s)
	})
	if got := findings(t, fixed); got != "" {
		t.Errorf("check once the TODOs are replaced = %q, want none", got)
	}
}

func TestCheckFailsAMappingThatNamesARouteOrFieldTheSpecLacks(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ mapping, want string }{
		"route":    {ghMapping("- path: /orgs/{org}/squads\n          params: [{name: org, config: org}]"), "/orgs/{org}/squads: the spec has no such route"},
		"field":    {ghMapping("", "        - {path: nope}"), `"nope" is not a field`},
		"nested":   {ghMapping("", "        - {path: owner.nope}"), `"owner.nope" is not a field`},
		"key part": {strings.Replace(ghMapping(""), "field: full_name}]", "field: ident}]", 1), "key part ident"},
		"view":     {ghMapping("- path: /orgs/{org}/repos\n          view: nope\n          params: [{name: org, config: org}]"), `view "nope" is not a schema`},
		"items":    {ghMapping("- path: /orgs/{org}/repos\n          items: results\n          params: [{name: org, config: org}]"), `items "results" is not a field`},
		"paging":   {ghMapping("- path: /orgs/{org}/repos\n          params: [{name: org, config: org}]\n          paging: {style: token, next: cursor, param: after}"), `paging.next "cursor" is not a field`},
		"param kind": {ghMapping("", "        - {path: name}") + `    - name: Team
      routes:
        - path: /orgs/{org}/teams
          params: [{name: org, from_kind: Repository, field: gone}]
      key: {key_type: team, parts: [{field: id}]}
`, "param org"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := findings(t, writeDirFrom(t, tc.mapping, fixtureSpec(t, "github")))
			if !strings.Contains(got, tc.want) {
				t.Errorf("check = %q, want it to say %q", got, tc.want)
			}
		})
	}
}

func TestCheckFailsAFieldThatNeedsAReasonAndHasNoneOrAnEmptyOrTODOOne(t *testing.T) {
	t.Parallel()
	for name, field := range map[string]string{
		"secret-looking camelCase": `        - {path: webhookSecret}`,
		"secret-looking dashed":    `        - {path: x-api-key, name: key_header}`,
		"whole map":                `        - {path: custom_properties, type: json}`,
		"whole object":             `        - {path: permissions, type: json}`,
	} {
		for reason, line := range map[string]string{"missing": "", "empty": `, reason: ""}`, "blank": `, reason: "  "}`, "TODO": `, reason: TODO}`, "todo": `, reason: todo}`} {
			t.Run(name+" with a "+reason+" reason", func(t *testing.T) {
				t.Parallel()
				f := field
				if line != "" {
					f = strings.TrimSuffix(f, "}") + line
				}
				if got := findings(t, writeDirFrom(t, ghMapping("", f), fixtureSpec(t, "github"))); !strings.Contains(got, "needs a reason") && !strings.Contains(got, "give a reason") {
					t.Errorf("check = %q, want it to ask for a reason", got)
				}
			})
		}
		t.Run(name+" with a reason passes", func(t *testing.T) {
			t.Parallel()
			f := strings.TrimSuffix(field, "}") + `, reason: "a public flag, not a credential"}`
			if got := findings(t, writeDirFrom(t, ghMapping("", f), fixtureSpec(t, "github"))); got != "" {
				t.Errorf("check = %q, want none: the reason is given", got)
			}
		})
	}
	// One key of a map is a leaf, and needs none.
	if got := findings(t, writeDirFrom(t, ghMapping("", `        - {path: custom_properties.team, name: team}`), fixtureSpec(t, "github"))); got != "" {
		t.Errorf("check of a single map key = %q, want none", got)
	}
}

func TestCheckFailsANamedPOSTWithoutAReasonAndChecksTheReadOnlyRuleAgainstTheSpec(t *testing.T) {
	t.Parallel()
	graphql := func(method, reason string) string {
		return `apiVersion: bearing/v1alpha1
kind: AdapterMapping
metadata: {name: t}
spec:
  namespace: com.test.gh
  version: 0.1.0
  key_namespace: gh
  kinds:
    - name: User
      routes:
        - {path: /graphql, items: data` + method + reason + `}
      key: {key_type: user, parts: [{field: login}]}
      fields:
        - {path: login}
`
	}
	gh := fixtureSpec(t, "github")
	if got := findings(t, writeDirFrom(t, graphql(", method: post", ", reason: \"the query is a read\""), gh)); got != "" {
		t.Errorf("a named POST with a reason that the spec describes = %q, want none", got)
	}
	for name, reason := range map[string]string{"no": "", "an empty": `, reason: ""`, "a TODO": `, reason: TODO`} {
		got := findings(t, writeDirFrom(t, graphql(", method: post", reason), gh))
		if !strings.Contains(got, "a named POST needs a reason") {
			t.Errorf("a named POST with %s reason: check = %q, want it to ask for one", name, got)
		}
	}
	// The spec describes only POST here, and the mapping reads with GET.
	if got := findings(t, writeDirFrom(t, graphql("", ""), gh)); !strings.Contains(got, "describes POST only") {
		t.Errorf("a GET of a POST-only route: check = %q, want the read-only rule against the spec to say so", got)
	}
	// And a named POST of a route the spec describes with GET only.
	if got := findings(t, writeDirFrom(t, ghMapping("- path: /orgs/{org}/teams\n          method: post\n          reason: ok\n          params: [{name: org, config: org}]"), gh)); !strings.Contains(got, "the spec has no such route") {
		t.Errorf("a POST of a GET-only route: check = %q, want a missing route", got)
	}
}

func TestCheckFailsASpecWhoseSumDiffersFromItsLockNamingBoth(t *testing.T) {
	t.Parallel()
	dir := initDir(t, "github", nil)
	specPath := filepath.Join(dir, spec.SpecFile)
	b, err := os.ReadFile(specPath) //nolint:gosec // a temp file
	if err != nil {
		t.Fatal(err)
	}
	locked := sha(b)
	edited := append(b, ' ')
	if err := os.WriteFile(specPath, edited, 0o600); err != nil { //nolint:gosec // a temp file
		t.Fatal(err)
	}
	got := findings(t, dir)
	if !strings.Contains(got, sha(edited)) || !strings.Contains(got, locked) {
		t.Errorf("check = %q, want both sums %s and %s", got, sha(edited), locked)
	}
}

// The lock's source is a host that does not exist, and check still passes: it
// reads the directory and does not fetch the spec again.
func TestCheckPassesWhenTheLocksSourceIsUnreachable(t *testing.T) {
	t.Parallel()
	dir := initDir(t, "github", nil)
	if err := os.WriteFile(filepath.Join(dir, spec.LockFile), []byte("source: https://unreachable.invalid/spec.json\nsha256: "+sha([]byte(fixtureSpecTrimmed(t, dir)))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := findings(t, dir); got != "" {
		t.Errorf("check = %q, want none", got)
	}
}

func fixtureSpecTrimmed(t *testing.T, dir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, spec.SpecFile)) //nolint:gosec // a temp file
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCheckAsksAReasonForASecretLookingKeyPartOrReferenceUnlessAFieldGivesOne(t *testing.T) {
	t.Parallel()
	const spc = `{"openapi":"3.0.0","paths":{
	  "/owners": {"get": {"responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "array", "items": {"properties": {"id": {"type": "string"}}}}}}}}}},
	  "/things": {"get": {"responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "array", "items": {"properties": {"apiKey": {"type": "string"}, "owner_secret": {"type": "string"}}}}}}}}}}}}`
	mapping := func(key, refField, fields string) string {
		return `apiVersion: bearing/v1alpha1
kind: AdapterMapping
metadata: {name: q}
spec:
  namespace: com.test.q
  version: 0.1.0
  key_namespace: q
  kinds:
    - name: Owner
      routes: [{path: /owners}]
      key: {key_type: owner, parts: [{field: id}]}
    - name: Thing
      routes: [{path: /things}]
      key: {key_type: thing, parts: [{field: ` + key + `}]}
      fields: [` + fields + `]
      references: [{name: owner, field: ` + refField + `, target_kind: Owner}]
`
	}
	for name, tc := range map[string]struct{ key, ref, fields, want string }{
		"key part":  {"apiKey", "owner_secret", `{path: owner_secret, reason: "a public handle"}`, "key part apiKey: the name looks secret"},
		"reference": {"apiKey", "owner_secret", `{path: apiKey, reason: "a public handle"}`, "reference owner: the name looks secret"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := findings(t, writeDirFrom(t, mapping(tc.key, tc.ref, tc.fields), spc)); !strings.Contains(got, tc.want) {
				t.Errorf("check = %q, want it to say %q", got, tc.want)
			}
		})
	}
	both := mapping("apiKey", "owner_secret", `{path: apiKey, reason: "a public handle"}, {path: owner_secret, reason: "a public handle"}`)
	if got := findings(t, writeDirFrom(t, both, spc)); got != "" {
		t.Errorf("check with a reason on each = %q, want none", got)
	}
}

func TestCheckReportsALineForAMistakeInTheMappingFile(t *testing.T) {
	t.Parallel()
	dir := writeDirFrom(t, "apiVersion: bearing/v1alpha1\nkind: AdapterMapping\nspec:\n  nmaespace: x\n", fixtureSpec(t, "github"))
	if got := findings(t, dir); !strings.Contains(got, "adapter_mapping.yaml:4:3") {
		t.Errorf("check = %q, want the file and line of the unknown field", got)
	}
}
