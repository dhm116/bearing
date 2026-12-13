package spec

import (
	"slices"
	"sort"
	"strings"
	"unicode"
)

// This file reads a spec the way `init` needs to: it finds the list routes,
// names the kinds, and walks an item's fields. Every guess is a suggestion the
// author edits; nothing here decides what is sent.

// listRoute is a GET route that lists items.
type listRoute struct {
	path  string
	items []string // the response field holding the list; empty: the response is the list
	node  any      // the schema of one item
	ref   string   // the item schema's name, when it is a $ref
}

// preferredLists are the response fields that usually hold a list, in order.
var preferredLists = []string{"items", "data", "results", "values", "entries", "records"}

// listRoutes finds the GET routes whose 200 response is a list. only, when
// not empty, limits them to those paths.
func (d *Doc) listRoutes(only []string) []listRoute {
	paths, _ := d.Lookup("paths").(map[string]any)
	names := make([]string, 0, len(paths))
	for p := range paths {
		names = append(names, p)
	}
	sort.Strings(names)
	var out []listRoute
	for _, p := range names {
		if len(only) > 0 && !slices.Contains(only, p) {
			continue
		}
		// A route that ends in a parameter fetches one item.
		if d.Operation("GET", p) == nil || lastSegment(p) == "" {
			continue
		}
		resp, _ := d.Resolve(d.ResponseSchema("GET", p)).(map[string]any)
		if resp == nil {
			continue
		}
		r := listRoute{path: p}
		if _, ok := resp["items"]; ok && d.isItem(resp["items"]) {
			r.node = resp["items"]
		} else if key, node := d.listField(resp); key != "" {
			r.items, r.node = []string{key}, node
		} else {
			continue
		}
		if m, ok := r.node.(map[string]any); ok {
			if ref, ok := m["$ref"].(string); ok {
				r.ref = ref[strings.LastIndex(ref, "/")+1:]
			}
		}
		if d.Resolve(r.node) == nil {
			continue
		}
		out = append(out, r)
	}
	return out
}

// listField finds the property of an object response that holds the list.
func (d *Doc) listField(resp map[string]any) (string, any) {
	props, _ := resp["properties"].(map[string]any)
	isList := func(k string) any {
		m, _ := d.Resolve(props[k]).(map[string]any)
		if !d.isItem(m["items"]) {
			return nil
		}
		return m["items"]
	}
	for _, k := range preferredLists {
		if it := isList(k); it != nil {
			return k, it
		}
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if it := isList(k); it != nil {
			return k, it
		}
	}
	return "", nil
}

// isItem reports whether a schema describes an object with fields: a list of
// text or numbers is not a list of items.
func (d *Doc) isItem(node any) bool {
	it, _ := d.Resolve(node).(map[string]any)
	return it["properties"] != nil || it["allOf"] != nil
}

// viewWords are prefixes of schema names that are views of one kind.
var viewWords = map[string]bool{"minimal": true, "full": true, "simple": true, "short": true, "basic": true, "summary": true, "brief": true}

// kindName names the kind of a list route: its item schema's name, such as
// Deployment from io.k8s.api.apps.v1.Deployment or Repository from
// minimal-repository, or else the route's last static segment, singular.
func kindName(r listRoute) string {
	src := r.ref
	if i := strings.LastIndex(src, "."); i >= 0 {
		src = src[i+1:]
	}
	if src == "" {
		segs := strings.Split(strings.Trim(r.path, "/"), "/")
		for i := len(segs) - 1; i >= 0; i-- {
			if !strings.HasPrefix(segs[i], "{") {
				src = singular(segs[i])
				break
			}
		}
	}
	words := Words(src)
	for len(words) > 1 && viewWords[words[0]] {
		words = words[1:]
	}
	var b strings.Builder
	for _, w := range words {
		rs := []rune(w)
		rs[0] = unicode.ToUpper(rs[0])
		b.WriteString(string(rs))
	}
	name := b.String()
	if name == "" || !unicode.IsLetter([]rune(name)[0]) {
		return "TODO"
	}
	return name
}

func singular(s string) string {
	switch {
	case strings.HasSuffix(s, "ies"):
		return s[:len(s)-3] + "y"
	case strings.HasSuffix(s, "sses"), strings.HasSuffix(s, "xes"), strings.HasSuffix(s, "ches"), strings.HasSuffix(s, "shes"):
		return s[:len(s)-2]
	case strings.HasSuffix(s, "s") && !strings.HasSuffix(s, "ss"):
		return s[:len(s)-1]
	}
	return s
}

func snake(s string) string { return strings.Join(Words(s), "_") }

// leaf is one field of an item.
type leaf struct {
	path   string // as written in a mapping: "spec.containers[].image"
	keys   []string
	typ    string // string, float, bool or time
	many   bool
	secret bool // the name looks secret; the subtree is not walked
	whole  bool // a map: listed one key at a time
}

const (
	maxLeafDepth = 6
	maxLeaves    = 200
)

// leaves lists the fields of an item schema, sorted by path.
func (d *Doc) leaves(node any) []leaf {
	var out []leaf
	d.walk(node, nil, "", &out, nil, 0)
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	if len(out) > maxLeaves {
		out = out[:maxLeaves]
	}
	return out
}

func escapeKey(k string) string {
	return strings.ReplaceAll(strings.ReplaceAll(k, `\`, `\\`), ".", `\.`)
}

// properties merges the properties of a node and of its allOf, oneOf and anyOf
// members, following $refs once each.
func (d *Doc) properties(node any, refs []string, into map[string]any, depth int) {
	m, ok := node.(map[string]any)
	if !ok || depth > maxSchemaDepth {
		return
	}
	if ref, ok := m["$ref"].(string); ok {
		if slices.Contains(refs, ref) {
			return
		}
		d.properties(d.Resolve(m), append(refs[:len(refs):len(refs)], ref), into, depth+1)
		return
	}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		if list, ok := m[k].([]any); ok {
			for _, s := range list {
				d.properties(s, refs, into, depth+1)
			}
		}
	}
	if props, ok := m["properties"].(map[string]any); ok {
		for k, v := range props {
			if _, dup := into[k]; !dup {
				into[k] = v
			}
		}
	}
}

func (d *Doc) walk(node any, keys []string, prefix string, out *[]leaf, refs []string, depth int) {
	if depth >= maxLeafDepth {
		return
	}
	props := map[string]any{}
	d.properties(node, refs, props, 0)
	for k, child := range props {
		path := prefix + escapeKey(k)
		ks := append(keys[:len(keys):len(keys)], k)
		if LooksSecret(k) {
			*out = append(*out, leaf{path: path, keys: ks, secret: true})
			continue
		}
		cref := refs
		if m, ok := child.(map[string]any); ok {
			if ref, ok := m["$ref"].(string); ok {
				if slices.Contains(refs, ref) {
					continue
				}
				cref = append(refs[:len(refs):len(refs)], ref)
			}
		}
		r, _ := d.Resolve(child).(map[string]any)
		if r == nil {
			continue
		}
		d.field(r, ks, path, out, cref, depth)
	}
}

// field adds the leaves of one property.
func (d *Doc) field(r map[string]any, ks []string, path string, out *[]leaf, refs []string, depth int) {
	sub := map[string]any{}
	d.properties(r, refs, sub, 0)
	typ, _ := r["type"].(string)
	switch {
	case len(sub) > 0:
		d.walk(r, ks, path+".", out, refs, depth+1)
	case typ == "array":
		it, _ := d.Resolve(r["items"]).(map[string]any)
		inner := map[string]any{}
		d.properties(it, refs, inner, 0)
		if len(inner) > 0 {
			d.walk(it, ks, path+"[].", out, refs, depth+1)
			return
		}
		*out = append(*out, leaf{path: path + "[]", keys: ks, typ: scalarType(it), many: true})
	case r["additionalProperties"] != nil && r["additionalProperties"] != false, typ == "object":
		*out = append(*out, leaf{path: path, keys: ks, whole: true})
	default:
		*out = append(*out, leaf{path: path, keys: ks, typ: scalarType(r)})
	}
}

// scalarType is the mapping's type for a schema: string, float, bool or time.
func scalarType(r map[string]any) string {
	typ, _ := r["type"].(string)
	format, _ := r["format"].(string)
	switch {
	case typ == "integer" || typ == "number":
		return "float"
	case typ == "boolean":
		return "bool"
	case format == "date-time":
		return "time"
	}
	return "string"
}
