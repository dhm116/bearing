package spec

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"bearing.example/pkg/vocab"
)

// InitOptions are what `init` is told.
type InitOptions struct {
	// Name is the adapter's name, which becomes metadata.name.
	Name string
	// Source is where the spec came from, a URL or a path, for spec.lock and
	// for the namespace guess.
	Source string
	// Routes limits the list routes read; empty means every list route.
	Routes []string
	// SchemaURL is the JSON Schema the mapping's first line names.
	SchemaURL string
}

// Draft is what `init` writes: the three runtime files, and notes for the
// author about what it left out.
type Draft struct {
	Mapping, Lock, Spec []byte
	Notes               []string
}

// Init guesses an adapter mapping from a spec. It ticks only identity fields
// (names and IDs), lists the rest as comments, flags names that look secret,
// and leaves TODO where it cannot guess. It never writes a reason: that is
// the author's to give. spec.json is trimmed to the routes the mapping reads.
func Init(raw []byte, o InitOptions) (*Draft, error) {
	d, err := ParseDoc(raw)
	if err != nil {
		return nil, err
	}
	routes := d.listRoutes(o.Routes)
	if len(routes) == 0 {
		return nil, errors.New("no route of the spec lists items (a GET whose 200 response is an array, or an object holding one)")
	}
	g := &guesser{d: d, o: o, byName: map[string]*gkind{}, shapes: map[string]string{}}
	g.kinds(routes)
	if len(g.order) == 0 {
		return nil, errors.New("every list route of the spec reads a secret or a payload kind; nothing to map")
	}
	g.order = g.sorted()
	for _, k := range g.order {
		g.fields(k)
	}
	for _, k := range g.order {
		g.params(k)
		g.references(k)
	}
	trimmed, err := d.trim(g.used())
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(trimmed)
	lock := fmt.Sprintf("source: %s\nsha256: %s\n", quote(lockSource(o.Source)), hex.EncodeToString(sum[:]))
	return &Draft{Mapping: g.yaml(), Lock: []byte(lock), Spec: trimmed, Notes: g.notes}, nil
}

// lockSource is what spec.lock records: a URL without its query or userinfo,
// or a file's base name, since the author's directories are no one else's.
func lockSource(s string) string {
	if !isURL(s) {
		return filepath.Base(s)
	}
	return redactSource(s)
}

// redactSource keeps a lock's source free of a query or userinfo, which may
// hold credentials.
func redactSource(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return s
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

type gkind struct {
	name   string
	routes []*groute
	fields []leaf // every leaf of the item, merged over the routes' views
	// key is what builds the record's key; ticked are the paths listed as
	// fields, and name their attribute names.
	keyType string
	key     []string // field paths, or "TODO"
	ticked  []leaf
	names   map[string]string
	refs    []gref
	// idField is the field other kinds' routes take their parameters from.
	idField string
	// refNames are the schema names that are views of this kind.
	refNames []string
}

type groute struct {
	listRoute
	params []gparam
	paging gpaging
}

type gparam struct {
	name     string
	fromKind string
	field    string
}

type gpaging struct {
	style, next, param, sizeParam string
	size                          int
}

type gref struct {
	name, field, target string
	guessed             bool
}

type guesser struct {
	d      *Doc
	o      InitOptions
	order  []*gkind
	byName map[string]*gkind
	// shapes holds the shape of each attribute and relation name so far, so a
	// name is never used with two shapes (the loader refuses that).
	shapes map[string]string
	notes  []string
}

// payloadFields are properties that hold arbitrary stored data, whose kinds
// (Secrets and ConfigMaps) are left out.
var payloadFields = []string{"data", "binaryData", "stringData"}

func (g *guesser) kinds(routes []listRoute) {
	for _, r := range routes {
		if bad := badParam(r.path); bad {
			g.notes = append(g.notes, fmt.Sprintf("left out the route %q: a path parameter name is not a plain name", r.path))
			continue
		}
		name := kindName(r)
		item, _ := g.d.Resolve(r.node).(map[string]any)
		props := map[string]any{}
		g.d.properties(item, nil, props, 0)
		skip := ""
		switch {
		case LooksSecret(name):
			skip = "its name looks secret"
		default:
			for _, p := range payloadFields {
				if m, _ := g.d.Resolve(props[p]).(map[string]any); m != nil && m["additionalProperties"] != nil {
					skip = "it holds stored payloads in " + p
				}
			}
		}
		if skip != "" {
			g.notes = append(g.notes, fmt.Sprintf("left out %s %q: %s", name, r.path, skip))
			continue
		}
		k := g.byName[name]
		if k == nil {
			k = &gkind{name: name, keyType: snake(name), names: map[string]string{}}
			g.byName[name] = k
			g.order = append(g.order, k)
		}
		k.routes = append(k.routes, &groute{listRoute: r})
		if r.ref != "" && !slices.Contains(k.refNames, r.ref) {
			k.refNames = append(k.refNames, r.ref)
		}
		have := map[string]bool{}
		for _, l := range k.fields {
			have[l.path] = true
		}
		for _, l := range g.d.leaves(r.node) {
			if !have[l.path] {
				k.fields = append(k.fields, l)
			}
		}
	}
}

var placeholders = regexp.MustCompile(`\{([^{}]*)\}`)

// paramName is what a path parameter may be called. The name is written into
// the mapping, so anything else, a newline above all, would be YAML of the
// spec's own.
var paramName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// badParam reports whether a path has a parameter with an odd name.
func badParam(path string) bool {
	return slices.ContainsFunc(routeParams(path), func(p string) bool { return !paramName.MatchString(p) })
}

func routeParams(path string) []string {
	var out []string
	for _, m := range placeholders.FindAllStringSubmatch(path, -1) {
		out = append(out, m[1])
	}
	return out
}

// lastSegment is a route's last path segment when it is not a parameter.
func lastSegment(path string) string {
	segs := strings.Split(strings.Trim(path, "/"), "/")
	if s := segs[len(segs)-1]; !strings.HasPrefix(s, "{") {
		return s
	}
	return ""
}

// idPaths are the fields that identify an item, best first.
//
// Not "key": on a keys API it is the key material.
var idPaths = []string{"id", "uid", "name", "metadata.name", "metadata.uid", "slug", "login"}

// namePaths are the fields another kind's route parameter most likely holds.
var namePaths = []string{"name", "metadata.name", "login", "slug", "id", "uid"}

// identity is the identity field set a field is ticked for: a top-level ID or
// name, or one under metadata.
var identity = map[string]bool{
	"id": true, "uid": true, "name": true, "full_name": true, "slug": true, "login": true, "namespace": true,
	"metadata.name": true, "metadata.namespace": true, "metadata.uid": true,
}

func (k *gkind) has(path string) bool {
	return slices.ContainsFunc(k.fields, func(l leaf) bool { return l.path == path && !l.secret && !l.whole })
}

func (k *gkind) first(paths []string) string {
	for _, p := range paths {
		if k.has(p) {
			return p
		}
	}
	return ""
}

// sorted orders kinds so a kind comes after the kinds whose items its routes'
// parameters name; a cycle falls back to the listed order, and its edge to a
// config parameter (see params).
func (g *guesser) sorted() []*gkind {
	provider := func(k *gkind) map[*gkind]bool {
		out := map[*gkind]bool{}
		for _, r := range k.routes {
			for _, p := range routeParams(r.path) {
				if src := g.provider(p, k); src != nil {
					out[src] = true
				}
			}
		}
		return out
	}
	var out []*gkind
	placed := map[*gkind]bool{}
	left := slices.Clone(g.order)
	for len(left) > 0 {
		pick := -1
		for i, k := range left {
			ready := true
			for src := range provider(k) {
				if !placed[src] {
					ready = false
				}
			}
			if ready {
				pick = i
				break
			}
		}
		if pick < 0 {
			pick = 0
		}
		placed[left[pick]] = true
		out = append(out, left[pick])
		left = slices.Delete(left, pick, pick+1)
	}
	return out
}

// provider is the kind whose list route is the collection a path parameter
// names: {namespace} is the item of /namespaces. It is never the kind itself.
func (g *guesser) provider(param string, not *gkind) *gkind {
	for _, k := range g.order {
		if k == not || k.first(namePaths) == "" {
			continue
		}
		for _, r := range k.routes {
			if s := lastSegment(r.path); s != "" && strings.EqualFold(singular(s), param) {
				return k
			}
		}
	}
	return nil
}

// fields picks the key and the ticked fields of a kind.
func (g *guesser) fields(k *gkind) {
	r0 := k.routes[0]
	id := ""
	// A single-item route beside the list, /things/{thing}, says which field
	// the item is fetched by.
	if hint := g.singleHint(r0.path); hint != "" && k.has(hint) {
		id = hint
	}
	if id == "" {
		id = k.first(idPaths)
	}
	k.idField = k.first(namePaths)
	k.key = nil
	// A parameter that scopes the route comes into the key first, so equal
	// names in two scopes stay two records: the field that carries it (the
	// namespace of a namespaced item), or else the Source's setting for it.
	// The key rule refuses a part that holds a "/", so full_name is no key.
	for _, p := range routeParams(r0.path) {
		carried := ""
		for _, cand := range []string{p, "metadata." + p} {
			if k.has(cand) && cand != id {
				carried = cand
				break
			}
		}
		switch {
		case carried != "":
			k.key = append(k.key, carried)
		case g.provider(p, k) == nil:
			k.key = append(k.key, "config:"+p)
		}
	}
	if id == "" {
		id = "TODO"
	}
	k.key = append(k.key, id)
	for _, l := range k.fields {
		if l.secret || l.whole {
			continue
		}
		if identity[l.path] || slices.Contains(k.key, l.path) {
			k.ticked = append(k.ticked, l)
			k.names[l.path] = g.name(k, l)
		}
	}
}

// singleHint finds a GET route one parameter below the list route and returns
// the parameter's name, the field its items are fetched by.
func (g *guesser) singleHint(list string) string {
	paths, _ := g.d.Lookup("paths").(map[string]any)
	for p := range paths {
		if rest, ok := strings.CutPrefix(p, list+"/{"); ok && strings.HasSuffix(rest, "}") && !strings.ContainsAny(rest, "/{") && g.d.Operation("GET", p) != nil {
			return strings.TrimSuffix(rest, "}")
		}
	}
	return ""
}

func shapeOf(l leaf) string {
	t := l.typ
	if t == "" {
		t = "string"
	}
	if l.many {
		return t + " many"
	}
	return t + " one"
}

// name picks an attribute name for a leaf that no earlier use gave another
// shape: the last key, then the whole path, then the path with the kind.
func (g *guesser) name(k *gkind, l leaf) string {
	used := map[string]bool{}
	for _, n := range k.names {
		used[n] = true
	}
	last := l.keys[len(l.keys)-1]
	for _, cand := range []string{snake(last), snake(strings.Join(l.keys, "_")), snake(k.name + "_" + strings.Join(l.keys, "_"))} {
		if cand == "" || cand[0] < 'a' || cand[0] > 'z' || used[cand] {
			continue
		}
		if old, ok := g.shapes[cand]; ok && old != shapeOf(l) {
			continue
		}
		g.shapes[cand] = shapeOf(l)
		return cand
	}
	return "TODO"
}

// params guesses where each route's path parameters come from: the kind whose
// list route is that collection, or else the Source's settings. A route may
// take values from one kind only.
func (g *guesser) params(k *gkind) {
	for _, r := range k.routes {
		fromKind := false
		for _, p := range routeParams(r.path) {
			gp := gparam{name: p}
			if src := g.provider(p, k); src != nil && !fromKind && g.indexOf(src) < g.indexOf(k) {
				gp.fromKind, gp.field = src.name, src.idField
				fromKind = true
			}
			r.params = append(r.params, gp)
		}
		r.paging = g.paging(r.path)
	}
}

func (g *guesser) indexOf(k *gkind) int { return slices.Index(g.order, k) }

// references guesses relations: a field that holds another kind's schema is an
// embedded reference, and one named like the kind plus an ID is a guessed one.
func (g *guesser) references(k *gkind) {
	taken := map[string]bool{}
	for _, n := range k.names {
		taken[n] = true
	}
	add := func(rf gref) {
		for _, a := range k.refs {
			if a.field == rf.field {
				return
			}
		}
		for n := rf.name; ; n += "_ref" {
			if _, used := g.shapes[n]; !used {
				g.shapes[n] = "relation"
				rf.name = n
				break
			}
		}
		k.refs = append(k.refs, rf)
	}
	node := k.routes[0].node
	// Embedded: a property whose schema is another kind's.
	props := map[string]any{}
	g.d.properties(g.d.Resolve(node), nil, props, 0)
	keys := make([]string, 0, len(props))
	for p := range props {
		keys = append(keys, p)
	}
	sort.Strings(keys)
	for _, p := range keys {
		m, _ := props[p].(map[string]any)
		ref, _ := m["$ref"].(string)
		if ref == "" || LooksSecret(p) {
			continue
		}
		name := ref[strings.LastIndex(ref, "/")+1:]
		for _, t := range g.order {
			if slices.Contains(t.refNames, name) {
				add(gref{name: snake(p), field: escapeKey(p), target: t.name})
			}
		}
	}
	// Guessed: owner_id, or ownerId, names the kind Owner.
	for _, l := range k.fields {
		if l.secret || l.whole || l.many || len(l.keys) != 1 {
			continue
		}
		w := words(l.keys[0])
		if len(w) < 2 || w[len(w)-1] != "id" {
			continue
		}
		stem := strings.Join(w[:len(w)-1], "")
		for _, t := range g.order {
			if strings.EqualFold(strings.Join(words(t.name), ""), stem) && len(t.key) == 1 && t.key[0] != "TODO" {
				add(gref{name: snake(stem), field: escapeKey(l.keys[0]), target: t.name, guessed: true})
			}
		}
	}
}

// coreKinds are the core vocabulary's kinds, which an adapter mapping may
// suggest a kind is narrower than.
func coreKinds() []string {
	var out []string
	for _, t := range vocab.Core().Terms {
		if t.Type.String() == "TERM_TYPE_KIND" {
			out = append(out, t.Name)
		}
	}
	return out
}

// namespace guesses the reverse-domain namespace from the spec's server. It
// never uses the URL the spec was fetched from, which may be a mirror. It
// returns "" when nothing says.
func (g *guesser) namespace() string {
	var host string
	if servers, _ := g.d.Lookup("servers").([]any); len(servers) > 0 {
		m, _ := servers[0].(map[string]any)
		s, _ := m["url"].(string)
		if u, err := url.Parse(s); err == nil && !strings.Contains(s, "{") {
			host = u.Hostname()
		}
	}
	if h, _ := g.d.Lookup("host").(string); host == "" && h != "" {
		host = strings.Split(h, ":")[0]
	}
	labels := strings.Split(strings.ToLower(host), ".")
	for len(labels) > 2 && (labels[0] == "api" || labels[0] == "www") {
		labels = labels[1:]
	}
	slices.Reverse(labels)
	ns := strings.Join(labels, ".")
	if !vocab.ValidNamespace(ns) {
		return ""
	}
	return ns
}

// used lists the routes the mapping reads, which spec.json keeps.
func (g *guesser) used() []string {
	var out []string
	for _, k := range g.order {
		for _, r := range k.routes {
			out = append(out, r.path)
		}
	}
	return out
}

// trim returns the spec holding only the given GET routes and what they
// reference, as indented JSON.
func (d *Doc) trim(paths []string) ([]byte, error) {
	out := map[string]any{}
	for _, k := range []string{"openapi", "swagger", "info", "servers", "host", "basePath", "schemes"} {
		if v, ok := d.root[k]; ok {
			out[k] = v
		}
	}
	kept := map[string]any{}
	var queue []any
	for _, p := range paths {
		item, _ := d.Lookup("paths", p).(map[string]any)
		entry := map[string]any{}
		for _, k := range []string{"get", "parameters"} {
			if v, ok := item[k]; ok {
				entry[k] = v
			}
		}
		kept[p] = entry
		queue = append(queue, entry)
	}
	out["paths"] = kept
	seen := map[string]bool{}
	for len(queue) > 0 {
		var refs []string
		refsIn(queue[0], &refs)
		queue = queue[1:]
		for _, ref := range refs {
			parts, ok := refParts(ref)
			if !ok || seen[ref] {
				continue
			}
			seen[ref] = true
			node := d.Lookup(parts...)
			if node == nil {
				continue
			}
			put(out, parts, node)
			queue = append(queue, node)
		}
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(out); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// refsIn lists the local $refs below v.
func refsIn(v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			if s, ok := c.(string); ok && k == "$ref" {
				*out = append(*out, s)
			} else {
				refsIn(c, out)
			}
		}
	case []any:
		for _, c := range x {
			refsIn(c, out)
		}
	}
}

// put sets the node at the keys of root, making the maps on the way.
func put(root map[string]any, parts []string, node any) {
	cur := root
	for _, p := range parts[:len(parts)-1] {
		next, ok := cur[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[p] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = node
}
