package spec

import (
	"slices"
	"sort"
	"strconv"
	"strings"
)

// quote writes s as a YAML double-quoted string.
func quote(s string) string { return strconv.Quote(s) }

// pagingParams are query parameters that carry a page token or set a page
// size, compared with case and punctuation removed.
var (
	tokenParams = map[string]bool{"continue": true, "pagetoken": true, "cursor": true, "nexttoken": true, "after": true, "startingafter": true, "pagecursor": true, "marker": true}
	tokenFields = map[string]bool{"continue": true, "nextpagetoken": true, "nexttoken": true, "nextcursor": true, "cursor": true, "endcursor": true}
	urlFields   = map[string]bool{"next": true, "nexturl": true, "nextlink": true, "nextpage": true}
	sizeParams  = map[string]bool{"limit": true, "perpage": true, "pagesize": true, "maxresults": true, "top": true, "size": true}
)

func compact(s string) string { return strings.Join(words(s), "") }

// defaultPageSize is the size init asks for when the spec names a size
// parameter and does not say its largest.
const defaultPageSize = 100

// paging guesses how a route pages from its query parameters, its response
// headers and its response fields.
func (g *guesser) paging(path string) gpaging {
	var out gpaging
	var queries []string
	size := defaultPageSize
	params, _ := g.d.Operation("GET", path)["parameters"].([]any)
	if more, ok := g.d.Lookup("paths", path, "parameters").([]any); ok {
		params = append(params, more...)
	}
	for _, p := range params {
		m, _ := g.d.Resolve(p).(map[string]any)
		name, _ := m["name"].(string)
		if in, _ := m["in"].(string); in != "query" || name == "" {
			continue
		}
		queries = append(queries, name)
		if sizeParams[compact(name)] && out.sizeParam == "" {
			out.sizeParam = name
			sch, _ := m["schema"].(map[string]any) // OpenAPI 3; Swagger 2 has the limits on the parameter
			for _, from := range []map[string]any{m, sch} {
				if mx, ok := from["maximum"].(float64); ok && int(mx) < size && mx > 0 {
					size = int(mx)
				}
			}
		}
	}
	if out.sizeParam != "" {
		out.size = size
	}
	resp, _ := g.d.Resolve(respObject(g.d, path)).(map[string]any)
	headers, _ := resp["headers"].(map[string]any)
	for h := range headers {
		if strings.EqualFold(h, "link") {
			out.style = "link_header"
			return out
		}
	}
	fields := g.d.ResponsePaths("GET", path)
	names := make([]string, 0, len(fields))
	for f := range fields {
		names = append(names, f)
	}
	sort.Slice(names, func(i, j int) bool {
		return len(names[i]) < len(names[j]) || (len(names[i]) == len(names[j]) && names[i] < names[j])
	})
	find := func(set map[string]bool) string {
		for _, f := range names {
			if strings.Contains(f, "*") {
				continue
			}
			if set[compact(f[strings.LastIndex(f, ".")+1:])] {
				return f
			}
		}
		return ""
	}
	for _, q := range queries {
		if tokenParams[compact(q)] {
			if next := find(tokenFields); next != "" {
				out.style, out.param, out.next = "token", q, next
				return out
			}
		}
	}
	if next := find(urlFields); next != "" {
		out.style, out.next = "next_url", next
	}
	return out
}

// respObject is the route's 200 response object, before its schema.
func respObject(d *Doc, path string) any {
	resp, _ := d.Operation("GET", path)["responses"].(map[string]any)
	return resp["200"]
}

// yaml writes the adapter mapping. Unticked fields are comments, which never
// reach the proto; a reason is never written, so check fails until the author
// gives one.
func (g *guesser) yaml() []byte {
	var b strings.Builder
	w := func(indent int, format string, args ...string) {
		b.WriteString(strings.Repeat("  ", indent))
		b.WriteString(format)
		for _, a := range args {
			b.WriteString(a)
		}
		b.WriteByte('\n')
	}
	if g.o.SchemaURL != "" {
		w(0, "# yaml-language-server: $schema=", g.o.SchemaURL)
	}
	w(0, "# Written by `bearing adapter init`. Edit it, then run `bearing adapter check` and `bearing adapter test`.")
	w(0, "# Nothing is sent unless it is listed under fields. TODO marks what init could not guess;")
	w(0, "# `check` fails until each is replaced.")
	w(0, "apiVersion: bearing/v1alpha1")
	w(0, "kind: AdapterMapping")
	w(0, "metadata:")
	w(1, "name: ", quote(g.o.Name))
	w(0, "spec:")
	ns := g.namespace()
	keyNS := "TODO"
	if ns == "" {
		ns = "TODO"
		w(1, "# TODO: the namespace your terms live in, a reverse domain such as com.example.")
	} else {
		keyNS = ns[strings.LastIndex(ns, ".")+1:]
		w(1, "# Guessed from the spec's server; use a domain you own. This namespace and key_namespace name your terms and keys.")
	}
	w(1, "namespace: ", ns)
	w(1, "version: 0.1.0")
	w(1, "key_namespace: ", keyNS)
	w(1, "kinds:")
	for _, k := range g.order {
		w(2, "- name: ", k.name)
		w(3, "routes:")
		for _, r := range k.routes {
			w(4, "- path: ", quote(r.path))
			if len(r.items) > 0 {
				w(5, "items: ", quote(escapeKey(r.items[0])))
			}
			if len(r.params) > 0 {
				w(5, "params:")
			}
			for _, p := range r.params {
				w(6, "- name: ", quote(p.name))
				if p.fromKind != "" {
					w(7, "from_kind: ", p.fromKind)
					w(7, "field: ", quote(p.field))
				} else {
					w(7, "config: ", quote(p.name), "  # set params.", p.name, " in the Source's settings")
				}
			}
			switch pg := r.paging; pg.style {
			case "":
				w(5, "# paging: none found; add it if the API pages")
			default:
				w(5, "paging:")
				w(6, "style: ", pg.style)
				if pg.next != "" {
					w(6, "next: ", quote(pg.next))
				}
				if pg.param != "" {
					w(6, "param: ", quote(pg.param))
				}
				if pg.sizeParam != "" {
					w(6, "size_param: ", quote(pg.sizeParam))
					w(6, "size: ", strconv.Itoa(pg.size))
				}
			}
		}
		w(3, "key:")
		w(4, "key_type: ", k.keyType)
		w(4, "parts:")
		for _, p := range k.key {
			if p == "TODO" {
				w(5, "- field: TODO  # no id or name field found")
			} else if cfg, ok := strings.CutPrefix(p, "config:"); ok {
				w(5, "- config: ", quote(cfg))
			} else {
				w(5, "- field: ", quote(p))
			}
		}
		g.writeFields(&b, k)
		if len(k.refs) > 0 {
			w(3, "references:")
		}
		for _, r := range k.refs {
			w(4, "- name: ", r.name)
			w(5, "field: ", quote(r.field))
			w(5, "target_kind: ", r.target)
			if r.guessed {
				w(5, "style: guessed  # a guess from the field's name: proposed, never asserted")
			}
		}
	}
	var sugg []string
	for _, k := range g.order {
		for _, c := range coreKinds() {
			if strings.EqualFold(c, k.name) {
				sugg = append(sugg, k.name)
			}
		}
	}
	if len(sugg) > 0 {
		w(1, "suggestions:")
		for _, s := range sugg {
			w(2, "- term: ", s)
			w(3, "predicate: broader")
			w(3, "object: ", s)
		}
	}
	return []byte(b.String())
}

// maxCandidates bounds the unticked fields listed per kind.
const maxCandidates = 60

func (g *guesser) writeFields(b *strings.Builder, k *gkind) {
	line := func(indent int, s string) {
		b.WriteString(strings.Repeat("  ", indent) + s + "\n")
	}
	line(3, "fields:")
	for _, l := range k.ticked {
		line(4, "- path: "+quote(l.path))
		line(5, "name: "+k.names[l.path])
		if l.typ != "" && l.typ != "string" {
			line(5, "type: "+l.typ)
		}
	}
	line(3, "# Unticked: uncomment a field to send it. Only ticked fields leave the process.")
	line(3, "# A map is listed one key at a time, as in metadata.labels.team.")
	listed := 0
	for _, l := range k.fields {
		if slices.ContainsFunc(k.ticked, func(t leaf) bool { return t.path == l.path }) {
			continue
		}
		switch {
		case l.secret:
			line(3, "# SECRET-LOOKING, sending it needs a reason you write:")
			line(3, "# - path: "+quote(l.path))
			continue
		case listed >= maxCandidates:
			continue
		case l.whole:
			line(3, "# - path: "+quote(l.path+".KEY")+"  # a map: replace KEY with a key to send")
		default:
			line(3, "# - path: "+quote(l.path))
			if l.typ != "" && l.typ != "string" {
				line(3, "#   type: "+l.typ)
			}
		}
		listed++
	}
}
