package spec_test

import (
	"strings"
	"testing"

	"bearing.example/adapters/openapi/spec"
)

// widgetsSpec is a Swagger 2 spec with the shapes the other fixtures lack:
// kinds named from their routes, a list under results, a next URL, a guessed
// reference, names that clash in shape, a free-form object and a size limit.
const widgetsSpec = `{
  "swagger": "2.0",
  "host": "api.widgets.example.org:8443",
  "paths": {
    "/widgets": {
      "parameters": [{"name": "page_size", "in": "query", "type": "integer", "maximum": 50}],
      "get": {"responses": {"200": {"description": "OK", "schema": {"properties": {
        "next": {"type": "string"},
        "results": {"type": "array", "items": {"properties": {
          "id": {"type": "string"}, "category_id": {"type": "string"}, "meta": {"type": "object"},
          "tags": {"type": "array", "items": {"type": "string"}}, "created": {"type": "string", "format": "date-time"},
          "ratio": {"type": "number"}, "active": {"type": "boolean"},
          "dims": {"type": "array", "items": {"properties": {"w": {"type": "integer"}}}}
        }}
      }}}}}}
    },
    "/categories": {
      "get": {"responses": {"200": {"description": "OK", "schema": {"type": "array", "items": {"properties": {"id": {"type": "integer"}, "name": {"type": "string"}}}}}}}
    },
    "/boxes": {
      "get": {"responses": {"200": {"description": "OK", "schema": {"type": "array", "items": {"properties": {"id": {"type": "integer"}}}}}}}
    },
    "/api-keys": {
      "get": {"responses": {"200": {"description": "OK", "schema": {"type": "array", "items": {"properties": {"id": {"type": "string"}}}}}}}
    },
    "/stats": {
      "get": {"responses": {"200": {"description": "OK", "schema": {"type": "array", "items": {"type": "string"}}}}}
    },
    "/odd": {
      "get": {"responses": {"200": {"description": "OK", "schema": {"properties": {"note": {"type": "string"}}}}}}
    },
    "/nothing": {"get": {"responses": {"204": {"description": "none"}}}}
  }
}`

func TestInitNamesKindsFromRoutesAndGuessesNextURLPagingSizeAndReferences(t *testing.T) {
	t.Parallel()
	d, err := spec.Init([]byte(widgetsSpec), spec.InitOptions{Name: "widgets"})
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, d)
	var names []string
	for _, k := range m.Spec.Kinds {
		names = append(names, k.Name)
	}
	if strings.Join(names, ",") != "Box,Category,Widget" {
		t.Errorf("kinds = %v, want Box, Category and Widget named from their routes; /api-keys looks secret, and the rest are not lists of items", names)
	}
	if m.Spec.Namespace != "org.example.widgets" {
		t.Errorf("namespace = %q, want org.example.widgets from the host, minus its api prefix and port", m.Spec.Namespace)
	}
	text := string(d.Mapping)
	for _, want := range []string{
		`items: "results"`, `style: next_url`, `next: "next"`, `size_param: "page_size"`, "size: 50",
		"style: guessed", `field: "category_id"`, "target_kind: Category",
		`# - path: "meta.KEY"`, `# - path: "dims[].w"`, `# - path: "tags[]"`, "#   type: time", "#   type: bool",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("mapping lacks %q:\n%s", want, text)
		}
	}
	if !strings.Contains(strings.Join(d.Notes, "\n"), "left out ApiKeys") && !strings.Contains(strings.Join(d.Notes, "\n"), "left out Api") {
		t.Errorf("notes = %v, want the secret-looking kind noted as left out", d.Notes)
	}
}

func TestInitRenamesAnAttributeWhoseNameIsTakenWithAnotherShape(t *testing.T) {
	t.Parallel()
	d, err := spec.Init([]byte(widgetsSpec), spec.InitOptions{Name: "widgets"})
	if err != nil {
		t.Fatal(err)
	}
	m := decode(t, d)
	ids := map[string]string{}
	for _, k := range m.Spec.Kinds {
		for _, f := range k.Fields {
			if f.Path == "id" {
				ids[k.Name] = f.Name
			}
		}
	}
	// Box and Category read id as a number and Widget as text: one name has one shape.
	if ids["Box"] != "id" || ids["Category"] != "id" || ids["Widget"] != "widget_id" {
		t.Errorf("id attribute names = %v, want Widget's text id renamed apart from the number ids", ids)
	}
}

func TestPathKeysSplitsAtDotsUnescapesAndDropsListMarkers(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"metadata.name":                      "metadata|name",
		`metadata.annotations.github\.com/x`: "metadata|annotations|github.com/x",
		"spec.containers[].image":            "spec|containers|image",
		`a\\b.c`:                             `a\b|c`,
	} {
		got, err := spec.PathKeys(in)
		if err != nil || strings.Join(got, "|") != want {
			t.Errorf("PathKeys(%q) = %v, %v; want %s", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "a..b", ".a", "a."} {
		if _, err := spec.PathKeys(bad); err == nil {
			t.Errorf("PathKeys(%q) = nil error, want an empty-segment error", bad)
		}
	}
}
