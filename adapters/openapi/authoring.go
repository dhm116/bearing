package openapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"bearing.example/adapters/openapi/spec"
	"bearing.example/pkg/adapter"
)

// This file is the authoring path (ADR 14): `bearing adapter check` and
// `test` run these against an adapter directory, with no network.

// Check reads the adapter directory and reports, offline, what is wrong with
// its mapping: a spec.json that does not match spec.lock, a route or field
// the spec lacks, a missing reason, and the mapping's own structure. An empty
// result means the adapter will start. The error is for a directory it cannot
// read at all.
func Check(dir string) ([]spec.Finding, error) {
	f, err := spec.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	var out []spec.Finding
	if _, err := f.Verify(); err != nil {
		out = append(out, spec.Finding{Where: spec.SpecFile, Msg: strings.TrimPrefix(err.Error(), "spec: ")})
	}
	mappingPath := filepath.Join(dir, spec.MappingFile)
	pb, err := ParseMapping(mappingPath, f.Mapping)
	if err != nil {
		return append(out, spec.Finding{Where: spec.MappingFile, Msg: err.Error()}), nil
	}
	doc, err := parseSpec(f.Spec)
	if err != nil {
		return append(out, spec.Finding{Where: spec.SpecFile, Msg: err.Error()}), nil
	}
	out = append(out, spec.Check(pb, doc.Doc)...)
	if len(out) == 0 {
		// The loader's own rules, which need no spec: names, keys, paging.
		if _, err := compile(mappingPath, pb); err != nil {
			out = append(out, spec.Finding{Where: spec.MappingFile, Msg: err.Error()})
		}
	}
	return out, nil
}

// ReplayBaseURL is the base URL a replay runs under. A fixture's Link header
// or next URL must name it, or the sync stops on the origin rule.
const ReplayBaseURL = "https://fixtures.invalid"

// configFixture is the fixture file that holds the Source's settings a replay
// needs: {"params": {"cluster": "demo"}}.
const configFixture = "config.json"

// exchange is one fixture: a response to a request.
type exchange struct {
	Method  string            `json:"method,omitempty"` // default GET
	Path    string            `json:"path"`
	Query   string            `json:"query,omitempty"` // matched exactly, in any order; empty matches a request with no query
	Status  int               `json:"status,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body"`
}

const (
	maxFixtureBytes = 16 << 20
	maxFixtures     = 4096
	// maxReplayPages bounds a replay: each fixture can answer a few pages.
	maxReplayPages = 10 * maxFixtures
)

// fixtures is an http.RoundTripper that answers from files and never touches
// the network.
type fixtures struct {
	byRoute   map[string][]exchange
	unmatched []string
}

func loadFixtures(dir string) (*fixtures, *Config, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("fixtures: %w", pathless(err))
	}
	fx := &fixtures{byRoute: map[string][]exchange{}}
	cfg := &Config{}
	n := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := spec.ReadRegular(path, maxFixtureBytes)
		if err != nil {
			return nil, nil, err
		}
		if e.Name() == configFixture {
			if err := strictJSON(b, cfg); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", path, err)
			}
			continue
		}
		if n++; n > maxFixtures {
			return nil, nil, fmt.Errorf("fixtures: more than %d files", maxFixtures)
		}
		var ex exchange
		if err := strictJSON(b, &ex); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
		if ex.Method == "" {
			ex.Method = http.MethodGet
		}
		if !strings.HasPrefix(ex.Path, "/") || len(ex.Body) == 0 {
			return nil, nil, fmt.Errorf("%s: want a path that starts with / and a body", path)
		}
		ex.Query = canonQuery(ex.Query)
		key := ex.Method + " " + ex.Path
		fx.byRoute[key] = append(fx.byRoute[key], ex)
	}
	if n == 0 {
		return nil, nil, fmt.Errorf("fixtures: no *.json response files in %s; see section 3 of docs/authoring-adapters.md for what a fixture holds", dir)
	}
	return fx, cfg, nil
}

func strictJSON(b []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("want one JSON value")
	}
	return nil
}

func pathless(err error) error {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// canonQuery sorts a query string, so a fixture's order does not matter.
func canonQuery(q string) string {
	if q == "" {
		return ""
	}
	v, err := url.ParseQuery(q)
	if err != nil {
		return q
	}
	return v.Encode()
}

// RoundTrip answers with the fixture whose method, path and query are the
// request's. A fixture never answers another query: a page that has no
// fixture of its own must not be served the first page again.
func (fx *fixtures) RoundTrip(req *http.Request) (*http.Response, error) {
	var exact *exchange
	list := fx.byRoute[req.Method+" "+req.URL.Path]
	for i := range list {
		if list[i].Query == canonQuery(req.URL.RawQuery) {
			exact = &list[i]
		}
	}
	if exact == nil {
		// Only the query's names are kept: a value may be a paging token.
		names := make([]string, 0)
		for k := range req.URL.Query() {
			names = append(names, k)
		}
		sort.Strings(names)
		fx.unmatched = append(fx.unmatched, req.Method+" "+req.URL.Path+" with query "+strings.Join(names, ","))
		return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
	}
	h := http.Header{"Content-Type": {"application/json"}}
	for k, v := range exact.Headers {
		h.Set(k, v)
	}
	status := exact.Status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(bytes.NewReader(exact.Body)), Request: req}, nil
}

// Replayed is the result of a replay.
type Replayed struct {
	// Observations are every observation of the sync, in the order sent.
	Observations adapter.Observations
	// Dropped counts, by kind and schema-path label, the fields the allow-list
	// dropped. A label is a path of the pinned spec or "other", never text of
	// a fixture.
	Dropped map[string]map[string]int
	a       *Adapter
}

// replayTime is the observation time of a replay, fixed so goldens do not
// move.
var replayTime = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Replay syncs the adapter in dir against the files in dir/fixtures, with no
// network and no token, and returns what it sent.
func Replay(ctx context.Context, dir string) (*Replayed, error) {
	a, err := Open(dir)
	if err != nil {
		return nil, err
	}
	fx, cfg, err := loadFixtures(filepath.Join(dir, "fixtures"))
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	r := &Replayed{Dropped: map[string]map[string]int{}, a: a}
	a.HTTP = &http.Client{Transport: fx}
	a.Now = func() time.Time { return replayTime }
	a.Getenv = func(string) string { return "" }
	a.OnDropped = func(kind, label string, n int) {
		if r.Dropped[kind] == nil {
			r.Dropped[kind] = map[string]int{}
		}
		r.Dropped[kind][label] += n
	}
	cfg.BaseURL = ReplayBaseURL
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	cursor := ""
	for range maxReplayPages {
		res, err := a.Sync(ctx, adapter.SyncParams{Config: raw, Cursor: cursor})
		if err != nil {
			if len(fx.unmatched) > 0 {
				err = fmt.Errorf("%w; no fixture for %s", err, strings.Join(fx.unmatched, "; "))
			}
			return nil, fmt.Errorf("openapi: replay: %w", err)
		}
		r.Observations = append(r.Observations, res.Observations...)
		if res.Done {
			if len(fx.unmatched) > 0 {
				return nil, fmt.Errorf("openapi: replay: a page was refused, and no fixture for %s", strings.Join(fx.unmatched, "; "))
			}
			return r, nil
		}
		cursor = res.NextCursor
	}
	return nil, fmt.Errorf("openapi: replay: the sync did not finish in %d pages", maxReplayPages)
}

// Explanation says how one kind is read: which field becomes which term, and
// which fields the allow-list dropped. It holds names and counts, never
// values.
type Explanation struct {
	Kind         string
	Routes       []string
	Key          string
	Fields       []ExplainedField
	Relations    []ExplainedRelation
	Observations int
	// Dropped lists the schema-path labels of the fields not sent, with the
	// number of times each was dropped.
	Dropped []ExplainedDrop
}

// ExplainedField is a mapped field and the term it becomes.
type ExplainedField struct {
	Path, Term, Type, Cardinality string
	Reason                        bool // the mapping gives a reason for it
}

// ExplainedRelation is a reference and the relation it becomes.
type ExplainedRelation struct{ Path, Term, Target, Style string }

// ExplainedDrop is a dropped field label and how many times it was dropped.
type ExplainedDrop struct {
	Label string
	Count int
}

func (p fieldPath) String() string {
	var b strings.Builder
	for i, s := range p {
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strings.ReplaceAll(strings.ReplaceAll(s.key, `\`, `\\`), ".", `\.`))
		if s.each {
			b.WriteString("[]")
		}
	}
	return b.String()
}

// Explain describes how the replayed adapter reads a kind, by its name in the
// mapping or in full.
func (r *Replayed) Explain(kindName string) (*Explanation, error) {
	m := r.a.m
	k := m.byName[strings.TrimPrefix(kindName, m.ns+":")]
	if k == nil {
		names := make([]string, 0, len(m.kinds))
		for _, kd := range m.kinds {
			names = append(names, kd.name)
		}
		return nil, fmt.Errorf("openapi: %q is not a kind of the mapping; it has %s", clip(kindName), strings.Join(names, ", "))
	}
	e := &Explanation{Kind: k.full}
	for _, rt := range k.routes {
		e.Routes = append(e.Routes, rt.method+" "+rt.path)
	}
	var parts []string
	for _, p := range k.key {
		switch {
		case p.field != nil:
			parts = append(parts, p.field.String())
		case p.config != "":
			parts = append(parts, "<params."+p.config+">")
		default:
			parts = append(parts, fmt.Sprintf("%q", p.value))
		}
	}
	e.Key = m.keyNS + ":" + k.keyType + "/" + strings.Join(parts, "/")
	for _, f := range k.fields {
		path := f.path.String()
		if f.path == nil {
			path = "(declared for middleware)"
		}
		e.Fields = append(e.Fields, ExplainedField{
			Path: path, Term: f.full, Type: shortEnum(f.vtype.String()), Cardinality: shortEnum(f.card.String()), Reason: hasReason(f.reason),
		})
	}
	for _, rf := range k.refs {
		path := rf.field.String()
		if rf.field == nil {
			path = "(declared for middleware)"
		}
		style := "embedded"
		if !rf.embedded {
			style = "guessed"
		}
		e.Relations = append(e.Relations, ExplainedRelation{Path: path, Term: rf.full, Target: rf.target.full, Style: style})
	}
	for _, o := range r.Observations {
		if o.GetData().GetEntity().GetKind() == k.full {
			e.Observations++
		}
	}
	for label, n := range r.Dropped[k.full] {
		e.Dropped = append(e.Dropped, ExplainedDrop{Label: label, Count: n})
	}
	slices.SortFunc(e.Dropped, func(a, b ExplainedDrop) int { return strings.Compare(a.Label, b.Label) })
	return e, nil
}

// shortEnum turns VALUE_TYPE_STRING into string.
func shortEnum(s string) string {
	if i := strings.LastIndex(s, "_"); i >= 0 {
		s = s[i+1:]
	}
	return strings.ToLower(s)
}
