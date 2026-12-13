package spec

import (
	"fmt"
	"slices"
	"strings"

	configv1alpha1 "bearing.example/gen/go/bearing/config/v1alpha1"
)

// Finding is one thing `check` found wrong with an adapter mapping.
type Finding struct {
	// Where names the kind, route or field, never a value from a response.
	Where string
	Msg   string
}

func (f Finding) String() string { return f.Where + ": " + f.Msg }

// HasReason reports whether a reason says something: empty and TODO are
// missing (ADR 14).
func HasReason(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && !strings.EqualFold(s, "todo")
}

// PathKeys splits a field path ("spec.containers[].image") into its keys. A
// backslash escapes a dot or itself, and "[]" after a key reads each element
// of a list; the markers are not part of the keys.
func PathKeys(p string) ([]string, error) {
	var keys []string
	var cur strings.Builder
	rs := []rune(p)
	for i := 0; i < len(rs); i++ {
		switch r := rs[i]; {
		case r == '\\' && i+1 < len(rs) && (rs[i+1] == '.' || rs[i+1] == '\\'):
			i++
			cur.WriteRune(rs[i])
		case r == '.':
			keys = append(keys, cur.String())
			cur.Reset()
		case r == '[' && i+1 < len(rs) && rs[i+1] == ']':
			i++
		default:
			cur.WriteRune(r)
		}
	}
	keys = append(keys, cur.String())
	if slices.Contains(keys, "") {
		return nil, fmt.Errorf("path %q has an empty segment", p)
	}
	return keys, nil
}

// Check validates an adapter mapping against the pinned spec, offline. It
// reports every route or field the spec lacks, every `reason:` that is
// required and missing, empty or TODO (a secret-looking field, a whole map or
// list of objects, a named POST), and a route whose method the spec does not
// describe, which is where the read-only rule is checked against the spec:
// the adapter reads with GET or QUERY, and POST only when the mapping names
// it with a reason. The mapping's own structure is checked by the loader.
func Check(m *configv1alpha1.AdapterMapping, d *Doc) []Finding {
	c := &checker{d: d, union: map[string]Paths{}}
	kinds := m.GetSpec().GetKinds()
	for _, k := range kinds {
		c.routes(k)
	}
	for _, k := range kinds {
		c.fields(k)
	}
	return c.out
}

type checker struct {
	d   *Doc
	out []Finding
	// union holds, by kind, every path any of the kind's routes describes.
	union map[string]Paths
}

func (c *checker) add(where, format string, args ...any) {
	c.out = append(c.out, Finding{Where: where, Msg: fmt.Sprintf(format, args...)})
}

func method(r *configv1alpha1.Route) string {
	switch r.GetMethod() {
	case configv1alpha1.HttpMethod_HTTP_METHOD_QUERY:
		return "QUERY"
	case configv1alpha1.HttpMethod_HTTP_METHOD_POST:
		return "POST"
	}
	return "GET"
}

func (c *checker) routes(k *configv1alpha1.MappedKind) {
	u := Paths{}
	c.union[k.GetName()] = u
	for _, r := range k.GetRoutes() {
		where := fmt.Sprintf("kind %s, route %s %s", k.GetName(), method(r), r.GetPath())
		if method(r) == "POST" && !HasReason(r.GetReason()) {
			c.add(where, "a named POST needs a reason that says why it only reads")
		}
		if c.d.Operation(method(r), r.GetPath()) == nil {
			msg := "the spec has no such route"
			for _, other := range []string{"get", "query", "post", "put", "patch", "delete"} {
				if c.d.Lookup("paths", r.GetPath(), other) != nil {
					msg += fmt.Sprintf("; it describes %s only, and the adapter reads with GET or QUERY (POST only when named)", strings.ToUpper(other))
					break
				}
			}
			c.add(where, "%s", msg)
			continue
		}
		var items []string
		if r.GetItems() != "" {
			var err error
			if items, err = PathKeys(r.GetItems()); err != nil {
				c.add(where, "items: %v", err)
				continue
			}
		}
		if r.GetView() != "" && c.d.Schema(r.GetView()) == nil {
			c.add(where, "view %q is not a schema of the spec", clip(r.GetView()))
			continue
		}
		if c.d.ResponseSchema(method(r), r.GetPath()) == nil {
			c.add(where, "the spec describes no JSON 200 response for it")
			continue
		}
		resp := c.d.ResponsePaths(method(r), r.GetPath())
		if len(items) > 0 && resp.Label(items) == "other" {
			c.add(where, "items %q is not a field of the response", clip(r.GetItems()))
		}
		if next := r.GetPaging().GetNext(); next != "" {
			if keys, err := PathKeys(next); err != nil || resp.Label(keys) == "other" {
				c.add(where, "paging.next %q is not a field of the response", clip(next))
			}
		}
		for p := range c.d.ItemPaths(method(r), r.GetPath(), r.GetView(), items) {
			u[p] = true
		}
	}
}

// exists reports whether a field path of a kind is a path its routes' items
// have in the spec.
func (c *checker) exists(where, kind, path string) ([]string, bool) {
	keys, err := PathKeys(path)
	if err != nil {
		c.add(where, "%v", err)
		return nil, false
	}
	if c.union[kind].Label(keys) == "other" {
		c.add(where, "%q is not a field of the kind's items in the spec", clip(path))
		return keys, false
	}
	return keys, true
}

func (c *checker) fields(k *configv1alpha1.MappedKind) {
	name := k.GetName()
	for _, f := range k.GetFields() {
		if f.GetPath() == "" {
			if LooksSecret(f.GetName()) && !HasReason(f.GetReason()) {
				c.add("kind "+name+", field "+f.GetName(), "the name looks secret; it needs a reason that says why it is safe to send")
			}
			continue
		}
		where := "kind " + name + ", field " + clip(f.GetPath())
		keys, ok := c.exists(where, name, f.GetPath())
		if !ok || HasReason(f.GetReason()) {
			continue
		}
		if LooksSecret(f.GetPath()) || LooksSecret(f.GetName()) {
			c.add(where, "the name looks secret; it needs a reason that says why it is safe to send")
		} else if c.container(name, keys) {
			c.add(where, "it names a whole map or a list of objects; list one key at a time, or give a reason")
		}
	}
	// A key part and a reference emit the value they read, as a field does, so
	// a secret-looking one needs the same reason: the one a field listing the
	// same path gives.
	reasoned := map[string]bool{}
	for _, f := range k.GetFields() {
		if HasReason(f.GetReason()) {
			reasoned[f.GetPath()] = true
		}
	}
	emits := func(where, path string) {
		if _, ok := c.exists(where, name, path); ok && LooksSecret(path) && !reasoned[path] {
			c.add(where, "the name looks secret and its value is emitted; list it under fields with a reason that says why it is safe to send")
		}
	}
	for _, p := range k.GetKey().GetParts() {
		if p.GetField() != "" {
			emits("kind "+name+", key part "+clip(p.GetField()), p.GetField())
		}
	}
	for _, r := range k.GetReferences() {
		if r.GetField() != "" {
			emits("kind "+name+", reference "+clip(r.GetName()), r.GetField())
		}
	}
	for _, r := range k.GetRoutes() {
		for _, p := range r.GetParams() {
			if p.GetFromKind() == "" || c.union[p.GetFromKind()] == nil {
				continue // the loader reports an unknown kind
			}
			c.exists(fmt.Sprintf("kind %s, route %s, param %s", name, r.GetPath(), p.GetName()), p.GetFromKind(), p.GetField())
		}
	}
}

// container reports whether the keys name a node with fields below it: a map,
// an object or a list of objects.
func (c *checker) container(kind string, keys []string) bool {
	u := c.union[kind]
	label := u.Label(keys)
	for p := range u {
		if strings.HasPrefix(p, label+".") {
			return true
		}
	}
	return false
}

func clip(s string) string {
	if len(s) > 64 {
		return s[:64] + "..."
	}
	return s
}
