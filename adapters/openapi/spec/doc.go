package spec

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Doc is a pinned OpenAPI 3 or Swagger 2 document, read as plain JSON. The
// adapter never needs it to decide what to call; it lists the paths the spec
// describes so a dropped field can be labelled, and `init` and `check` read
// it to guess and to validate.
type Doc struct{ root map[string]any }

// ParseDoc decodes a spec, which must be a JSON object.
func ParseDoc(raw []byte) (*Doc, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("not a JSON object (a YAML spec? convert it with yq -o=json): %w", err)
	}
	return &Doc{root: root}, nil
}

// Paths is every path a schema describes, written "a.b.c", with "*" for the
// key of a map. Lists add no segment.
type Paths map[string]bool

// Label names a response path for a metric: the schema path with map keys
// collapsed to "*", or "other" for a path the spec does not describe. Nothing
// of the response's own text reaches a label.
func (s Paths) Label(keys []string) string {
	prefix := ""
	for _, k := range keys {
		if cand := join(prefix, k); s[cand] {
			prefix = cand
		} else if cand = join(prefix, "*"); s[cand] {
			prefix = cand
		} else {
			return "other"
		}
	}
	return prefix
}

func join(prefix, k string) string {
	if prefix == "" {
		return k
	}
	return prefix + "." + k
}

// maxSchemaDepth bounds the walk of a schema, which may nest deeply or loop.
const maxSchemaDepth = 24

// ItemPaths lists the paths the spec describes for an item of the route: the
// view schema, or else the route's 200 response, narrowed to the items field.
// A schema the spec lacks describes nothing.
func (d *Doc) ItemPaths(method, path, view string, items []string) Paths {
	out := Paths{}
	d.collect(d.ItemSchema(method, path, view, items), "", out, nil, 0)
	return out
}

// ResponsePaths lists the paths of the route's whole 200 response, such as
// the field that holds the next page's token.
func (d *Doc) ResponsePaths(method, path string) Paths {
	out := Paths{}
	d.collect(d.ResponseSchema(method, path), "", out, nil, 0)
	return out
}

// ItemSchema is the schema node of one item of a route.
func (d *Doc) ItemSchema(method, path, view string, items []string) any {
	if view != "" {
		return d.Schema(view)
	}
	node := d.ResponseSchema(method, path)
	// The response is the list; its items are the item.
	for _, k := range items {
		m, _ := d.Resolve(node).(map[string]any)
		props, _ := m["properties"].(map[string]any)
		node = props[k]
	}
	return d.itemOf(node)
}

// Schema returns a named schema of the document, in OpenAPI 3 or 2 form, or
// nil.
func (d *Doc) Schema(name string) any {
	if node := d.Lookup("components", "schemas", name); node != nil {
		return node
	}
	return d.Lookup("definitions", name)
}

// Lookup walks the document by keys.
func (d *Doc) Lookup(keys ...string) any {
	var cur any = d.root
	for _, k := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[k]
	}
	return cur
}

// Operation returns the operation at a path and method, or nil.
func (d *Doc) Operation(method, path string) map[string]any {
	op, _ := d.Lookup("paths", path, strings.ToLower(method)).(map[string]any)
	return op
}

// ResponseSchema is the schema of the route's 200 JSON response, in OpenAPI 3
// or 2 form.
func (d *Doc) ResponseSchema(method, path string) any {
	op := d.Operation(method, path)
	resp, _ := op["responses"].(map[string]any)
	ok, _ := d.Resolve(resp["200"]).(map[string]any)
	if s := ok["schema"]; s != nil {
		return s
	}
	content, _ := ok["content"].(map[string]any)
	js, _ := content["application/json"].(map[string]any)
	return js["schema"]
}

// itemOf returns the element schema of an array schema, or node itself.
func (d *Doc) itemOf(node any) any {
	if m, _ := d.Resolve(node).(map[string]any); m != nil && m["items"] != nil {
		return m["items"]
	}
	return node
}

// Resolve follows a local $ref ("#/a/b"). A reference outside the document
// resolves to nil.
func (d *Doc) Resolve(node any) any {
	for range 8 {
		m, ok := node.(map[string]any)
		if !ok {
			return node
		}
		ref, ok := m["$ref"].(string)
		if !ok {
			return node
		}
		parts, ok := refParts(ref)
		if !ok {
			return nil // a reference outside the document
		}
		node = d.Lookup(parts...)
	}
	return nil
}

// refParts splits a local reference "#/a/b" into its keys, undoing JSON
// Pointer escapes.
func refParts(ref string) ([]string, bool) {
	rest, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil, false
	}
	parts := strings.Split(rest, "/")
	for i, p := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
	}
	return parts, true
}

// collect adds every path below node to out. refs holds the $refs being
// followed, so a schema that contains itself stops.
func (d *Doc) collect(node any, prefix string, out Paths, refs []string, depth int) {
	m, ok := node.(map[string]any)
	if !ok || depth > maxSchemaDepth {
		return
	}
	if ref, ok := m["$ref"].(string); ok {
		for _, r := range refs {
			if r == ref {
				return
			}
		}
		d.collect(d.Resolve(m), prefix, out, append(refs[:len(refs):len(refs)], ref), depth+1)
		return
	}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		if list, ok := m[k].([]any); ok {
			for _, s := range list {
				d.collect(s, prefix, out, refs, depth+1)
			}
		}
	}
	if props, ok := m["properties"].(map[string]any); ok {
		for k, v := range props {
			p := join(prefix, k)
			out[p] = true
			d.collect(v, p, out, refs, depth+1)
		}
	}
	if ap := m["additionalProperties"]; ap != nil && ap != false {
		p := join(prefix, "*")
		out[p] = true
		d.collect(ap, p, out, refs, depth+1)
	}
	d.collect(m["items"], prefix, out, refs, depth+1)
}
