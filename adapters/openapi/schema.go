package openapi

import (
	"encoding/json"
	"fmt"
	"strings"
)

// specDoc is the pinned spec, decoded only so the paths it describes can be
// listed. The adapter never needs it to decide what to call.
type specDoc struct{ root map[string]any }

func parseSpec(raw []byte) (*specDoc, error) {
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("not a JSON object: %w", err)
	}
	return &specDoc{root: root}, nil
}

// schemaPaths is every path a schema describes, written "a.b.c", with "*" for
// the key of a map. Lists add no segment.
type schemaPaths map[string]bool

// label names a response path for a metric: the schema path with map keys
// collapsed to "*", or "other" for a path the spec does not describe. Nothing
// of the response's own text reaches a label.
func (s schemaPaths) label(keys []string) string {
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

// pathsFor lists the paths the spec describes for an item of the route: its
// view, or else the route's 200 response. A schema the spec lacks describes
// nothing, so every dropped field of the route is "other".
func (d *specDoc) pathsFor(r *route) schemaPaths {
	out := schemaPaths{}
	var node any
	if v := r.pb.GetView(); v != "" {
		node = d.lookup("components", "schemas", v)
		if node == nil {
			node = d.lookup("definitions", v)
		}
	} else {
		node = d.responseSchema(r)
		// The response is the list; its items are the item.
		if len(r.items) > 0 {
			node = d.child(node, r.items)
		}
		node = d.itemOf(node)
	}
	d.collect(node, "", out, nil, 0)
	return out
}

// lookup walks the document by keys.
func (d *specDoc) lookup(keys ...string) any {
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

// responseSchema is the schema of the route's 200 JSON response, in OpenAPI 3
// or 2 form.
func (d *specDoc) responseSchema(r *route) any {
	op, _ := d.lookup("paths", r.path, strings.ToLower(r.method)).(map[string]any)
	resp, _ := op["responses"].(map[string]any)
	ok, _ := d.resolve(resp["200"]).(map[string]any)
	if s := ok["schema"]; s != nil {
		return s
	}
	content, _ := ok["content"].(map[string]any)
	js, _ := content["application/json"].(map[string]any)
	return js["schema"]
}

// child follows keys through properties of a schema.
func (d *specDoc) child(node any, keys fieldPath) any {
	for _, k := range keys {
		m, _ := d.resolve(node).(map[string]any)
		props, _ := m["properties"].(map[string]any)
		node = props[k.key]
	}
	return node
}

// itemOf returns the element schema of an array schema, or node itself.
func (d *specDoc) itemOf(node any) any {
	if m, _ := d.resolve(node).(map[string]any); m != nil && m["items"] != nil {
		return m["items"]
	}
	return node
}

// resolve follows a local $ref ("#/a/b").
func (d *specDoc) resolve(node any) any {
	for range 8 {
		m, ok := node.(map[string]any)
		if !ok {
			return node
		}
		ref, ok := m["$ref"].(string)
		if !ok {
			return node
		}
		rest, ok := strings.CutPrefix(ref, "#/")
		if !ok {
			return nil // a reference outside the document
		}
		parts := strings.Split(rest, "/")
		for i, p := range parts {
			parts[i] = strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")
		}
		node = d.lookup(parts...)
	}
	return nil
}

// collect adds every path below node to out. refs holds the $refs being
// followed, so a schema that contains itself stops.
func (d *specDoc) collect(node any, prefix string, out schemaPaths, refs []string, depth int) {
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
		d.collect(d.resolve(m), prefix, out, append(refs[:len(refs):len(refs)], ref), depth+1)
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

// labels returns the paths the spec describes for the route's items, built on
// first use.
func (a *Adapter) labels(r *route) schemaPaths {
	r.schemaOnce.Do(func() { r.schema = a.spec.pathsFor(r) })
	return r.schema
}
