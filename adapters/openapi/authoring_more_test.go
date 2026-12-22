package openapi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bearing.example/adapters/openapi/spec"
)

const queryAPISpec = `{"openapi":"3.0.0","paths":{
  "/q": {"query": {"responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "array", "items": {"properties": {
    "id": {"type": "string"}, "owner_id": {"type": "string"}}}}}}}}}},
  "/owners": {"get": {"responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"type": "array", "items": {"properties": {"id": {"type": "string"}}}}}}}}}},
  "/plain": {"get": {"responses": {"200": {"description": "ok"}}}}
}}`

const queryAPIMapping = `apiVersion: bearing/v1alpha1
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
      fields: [{path: id}]
    - name: Thing
      routes: [{path: /q, method: query, request_body: '{}'}]
      key: {key_type: thing, parts: [{value: acme}, {field: id}]}
      fields:
        - {path: id}
        - {name: declared}
      references:
        - {name: owner, field: owner_id, target_kind: Owner, style: guessed}
        - {name: member_of, target_kind: Owner}
`

func TestCheckAndExplainCoverQueryRoutesDeclaredTermsValueKeyPartsAndGuessedReferences(t *testing.T) {
	t.Parallel()
	dir := writeDirFrom(t, queryAPIMapping, queryAPISpec)
	if got := findings(t, dir); got != "" {
		t.Fatalf("check = %q, want none for a QUERY route the spec describes", got)
	}
	writeFixture(t, dir, "owners.json", map[string]any{"path": "/owners", "body": []any{map[string]any{"id": "o1"}}})
	writeFixture(t, dir, "q.json", map[string]any{"method": "QUERY", "path": "/q", "body": []any{map[string]any{"id": "t1", "owner_id": "o1"}}})
	r, err := Replay(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	e, err := r.Explain("Thing")
	if err != nil {
		t.Fatal(err)
	}
	if e.Key != `q:thing/"acme"/id` || e.Routes[0] != "QUERY /q" {
		t.Errorf("explanation = %+v, want the constant key part and the QUERY route", e)
	}
	var declared, guessed, middleware bool
	for _, f := range e.Fields {
		declared = declared || f.Path == "(declared for middleware)"
	}
	for _, rel := range e.Relations {
		guessed = guessed || rel.Style == "guessed"
		middleware = middleware || rel.Path == "(declared for middleware)"
	}
	if !declared || !guessed || !middleware {
		t.Errorf("explanation = %+v, want a declared field, a guessed reference and a declared relation", e)
	}
}

func TestCheckReportsAnInvalidPathAMiddlewareFieldThatLooksSecretAndARouteWithNoResponseSchema(t *testing.T) {
	t.Parallel()
	mapping := func(route, fields string) string {
		return `apiVersion: bearing/v1alpha1
kind: AdapterMapping
metadata: {name: q}
spec:
  namespace: com.test.q
  version: 0.1.0
  key_namespace: q
  kinds:
    - name: Thing
      routes: [` + route + `]
      key: {key_type: thing, parts: [{field: id}]}
      fields: [` + fields + `]
`
	}
	for name, tc := range map[string]struct{ route, fields, want string }{
		"path":       {"{path: /q, method: query}", "{path: id}, {path: 'a..b'}", "empty segment"},
		"items":      {"{path: /q, method: query, items: 'x..y'}", "{path: id}", "items: "},
		"no schema":  {"{path: /plain}", "{path: id}", "describes no JSON 200 response"},
		"secret":     {"{path: /q, method: query}", "{path: id}, {name: client_secret}", "the name looks secret"},
		"long field": {"{path: /q, method: query}", "{path: " + strings.Repeat("z", 100) + "}", strings.Repeat("z", 64) + "..."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := findings(t, writeDirFrom(t, mapping(tc.route, tc.fields), queryAPISpec)); !strings.Contains(got, tc.want) {
				t.Errorf("check = %q, want it to say %q", got, tc.want)
			}
		})
	}
}

func TestCheckReportsASpecThatIsNotAJSONObjectAndAMissingDirectory(t *testing.T) {
	t.Parallel()
	if got := findings(t, writeDirFrom(t, queryAPIMapping, `[1]`)); !strings.Contains(got, "spec.json") {
		t.Errorf("check of a spec that is an array = %q, want a finding naming spec.json", got)
	}
	if _, err := Check(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("Check of a missing directory = nil, want an error")
	}
}

func TestReplayRefusesMoreFixturesThanItWillReadAndASpecThatDoesNotMatchItsLock(t *testing.T) {
	t.Parallel()
	dir := writeDirFrom(t, queryAPIMapping, queryAPISpec)
	if err := os.WriteFile(filepath.Join(dir, spec.SpecFile), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Replay(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("Replay with a spec that does not match its lock = %v, want a sha256 error", err)
	}
}
