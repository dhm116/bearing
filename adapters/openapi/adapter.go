// Package openapi is Bearing's generic adapter (ADR 12, ADR 14). It reads one
// API by following an adapter mapping, a directory's adapter_mapping.yaml
// pinned to its spec by spec.lock, and emits observations in the mapping's own
// vocabulary.
//
// What it guarantees, for every API it runs:
//
//   - Read-only: it calls GET and QUERY, and a POST only when the mapping names
//     that route and says why.
//   - Only listed fields leave the process. A field the mapping does not list
//     is counted as dropped, and a middleware's additions are checked again
//     after it runs.
//   - The token goes only to the base URL's origin. A paging link, redirect or
//     response URL that points anywhere else stops that kind's sync.
//   - It never emits a core term: the mapping's names live in its namespace,
//     and the operator's mappings give them meaning.
//
// Middleware, for what a mapping cannot say, is registered with Adapter.Use in
// a small main that serves the adapter with adapter.Main.
package openapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"bearing.example/adapters/openapi/spec"
	configv1alpha1 "bearing.example/gen/go/bearing/config/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/model"
	"bearing.example/pkg/telemetry"
)

// Source is the CloudEvents source for this adapter's observations.
const Source = "adapter/openapi"

// Version is this adapter's version.
const Version = "0.1.0"

// maxCursorBytes bounds the cursor, which carries the parameter values read so
// far.
const maxCursorBytes = 1 << 20

// Config is a Source's settings for the adapter. The token is read from the
// environment variable TokenEnv names, never from config.
type Config struct {
	// BaseURL is the API's root. Credentials go to this origin only.
	BaseURL string `json:"base_url"`
	// TokenEnv names the variable holding the bearer token. Empty: no token.
	TokenEnv string `json:"token_env,omitempty"`
	// Params are the values a mapping's config parameters and key parts read.
	Params map[string]string `json:"params,omitempty"`
}

const configSchema = `{
  "type": "object",
  "required": ["base_url"],
  "additionalProperties": false,
  "properties": {
    "base_url": {"type": "string", "description": "The API's root URL; credentials are sent to this origin only"},
    "token_env": {"type": "string", "description": "Environment variable holding the bearer token"},
    "params": {"type": "object", "additionalProperties": {"type": "string"}, "description": "Values for the adapter mapping's config parameters and key parts"}
  }
}`

// Adapter implements adapter.Adapter for an adapter mapping.
type Adapter struct {
	HTTP *http.Client
	// Now and Getenv are replaceable for tests.
	Now    func() time.Time
	Getenv func(string) string

	m    *mapping
	spec *specDoc
	mw   map[string][]Middleware
	// OnDropped, if set, is told how many fields of a kind the allow-list
	// dropped, by schema-path label, never by response text. `bearing adapter
	// test --explain` uses it. It runs on the goroutine that is syncing and
	// must not block.
	OnDropped func(kind, label string, n int)
	// takesMapping is set by Open: only an adapter that reads a directory the
	// Source names says so in Describe (ADR 14).
	takesMapping bool
	// maxBody bounds a response; zero means 64 MiB. Tests lower it.
	maxBody int64
}

var _ adapter.Adapter = (*Adapter)(nil)

// Open reads the adapter directory dir and returns the adapter it describes.
// It fails, naming the path, when the directory or one of its files is
// missing or unreadable, when spec.json does not match spec.lock, or when the
// mapping is invalid.
func Open(dir string) (*Adapter, error) {
	f, err := spec.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	a, err := New(f)
	if err != nil {
		return nil, err
	}
	a.takesMapping = true // the server named this directory; embedded files (New) come with the binary
	return a, nil
}

// New returns an adapter for files, which a binary with middleware embeds. The
// spec is verified against its lock here, at start.
func New(f spec.Files) (*Adapter, error) {
	if _, err := f.Verify(); err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	mappingPath := spec.MappingFile
	if f.Dir != "" {
		mappingPath = filepath.Join(f.Dir, spec.MappingFile)
	}
	pb, err := ParseMapping(mappingPath, f.Mapping)
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	m, err := compile(mappingPath, pb)
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	doc, err := parseSpec(f.Spec)
	if err != nil {
		specPath := spec.SpecFile
		if f.Dir != "" {
			specPath = filepath.Join(f.Dir, spec.SpecFile)
		}
		return nil, fmt.Errorf("openapi: %s: %w", specPath, err)
	}
	return &Adapter{
		HTTP:   &http.Client{Timeout: 30 * time.Second, Transport: otelhttp.NewTransport(http.DefaultTransport)},
		Now:    time.Now,
		Getenv: os.Getenv,
		m:      m, spec: doc, mw: map[string][]Middleware{},
	}, nil
}

// Describe implements adapter.Adapter.
func (a *Adapter) Describe(context.Context) (adapter.DescribeResult, error) {
	res := adapter.DescribeResult{
		Name: "openapi", Version: Version, ConfigSchema: json.RawMessage(configSchema), TakesAdapterMapping: a.takesMapping,
		Module: a.Module(), Suggestions: a.Suggestions(),
	}
	for _, k := range a.m.kinds {
		res.Emits = append(res.Emits, model.Kind(k.full))
		for _, r := range k.routes {
			if acc := r.method + " " + r.path; !slices.Contains(res.Access, acc) {
				res.Access = append(res.Access, acc)
			}
		}
	}
	return res, nil
}

// Handle implements adapter.Adapter; webhooks are not supported.
func (a *Adapter) Handle(context.Context, adapter.HandleParams) (adapter.HandleResult, error) {
	return adapter.HandleResult{}, adapter.ErrNotSupported
}

func invalid(format string, args ...any) error {
	return &adapter.Error{Code: adapter.CodeInvalidParams, Message: fmt.Sprintf(format, args...)}
}

func parseConfig(raw json.RawMessage) (*Config, *url.URL, error) {
	var c Config
	if len(raw) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil {
			return nil, nil, invalid("config: %v", err)
		}
	}
	if err := adapter.CheckAPIURL("base_url", c.BaseURL); err != nil {
		return nil, nil, err
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, nil, invalid("config: base_url must be a URL with no query or fragment")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if c.TokenEnv != "" {
		if err := adapter.CheckEnvName("token_env", c.TokenEnv); err != nil {
			return nil, nil, err
		}
	}
	return &c, u, nil
}

// cursor is the adapter's paging state: the position in kinds x routes x
// parameter values, the next page's token or URL, the parameter values read so
// far, and the kinds whose sync stopped.
type cursor struct {
	K      int                 `json:"k"`
	R      int                 `json:"r"`
	C      int                 `json:"c"`
	Next   string              `json:"n,omitempty"`
	Vals   map[string][]string `json:"v,omitempty"`
	Failed []string            `json:"f,omitempty"`
	// Seen holds a short hash of each page token or URL fetched for the
	// current route and parameter value, so a loop of any length ends.
	Seen []string `json:"s,omitempty"`
}

func valKey(kind string, p fieldPath) string { return kind + "/" + strings.Join(p.keys(), ".") }

// plan says which kinds a sync reads, and which of those it emits. A kind that
// is not enabled is still read when an enabled kind takes its parameters from
// it, but nothing is emitted for it.
type plan struct{ read, emit map[*kind]bool }

func (a *Adapter) plan(enabled []model.Kind) plan {
	p := plan{read: map[*kind]bool{}, emit: map[*kind]bool{}}
	for _, k := range a.m.kinds {
		p.emit[k] = len(enabled) == 0 || slices.Contains(enabled, model.Kind(k.full))
		p.read[k] = p.emit[k]
	}
	for i := len(a.m.kinds) - 1; i >= 0; i-- {
		if k := a.m.kinds[i]; p.read[k] {
			for _, r := range k.routes {
				if r.listParam >= 0 {
					p.read[r.params[r.listParam].from] = true
				}
			}
		}
	}
	return p
}

// combos returns the parameter values of each request a route makes: one set,
// or one per value of the list parameter.
func (a *Adapter) combos(r *route, cur *cursor, cfg *Config) ([]map[string]string, error) {
	base := map[string]string{}
	for _, p := range r.params {
		switch {
		case p.from != nil:
		case p.config != "":
			v := cfg.Params[p.config]
			if v == "" {
				return nil, invalid("config: params.%s is required", p.config)
			}
			base[p.name] = v
		default:
			base[p.name] = p.value
		}
	}
	if r.listParam < 0 {
		return []map[string]string{base}, nil
	}
	p := r.params[r.listParam]
	var out []map[string]string
	for _, v := range cur.Vals[valKey(p.from.name, p.field)] {
		c := map[string]string{p.name: v}
		for k, bv := range base {
			c[k] = bv
		}
		out = append(out, c)
	}
	return out, nil
}

// settle moves the cursor past kinds that are not read or already stopped, and
// past routes with nothing left to request. It reports whether the sync is
// finished.
func (a *Adapter) settle(cur *cursor, cfg *Config, pl plan) (bool, error) {
	for cur.K < len(a.m.kinds) {
		k := a.m.kinds[cur.K]
		if !pl.read[k] || slices.Contains(cur.Failed, k.name) || cur.R >= len(k.routes) {
			cur.K, cur.R, cur.C, cur.Next, cur.Seen = cur.K+1, 0, 0, "", nil
			continue
		}
		cs, err := a.combos(k.routes[cur.R], cur, cfg)
		if err != nil {
			return false, err
		}
		if cur.C >= len(cs) {
			cur.R, cur.C, cur.Next, cur.Seen = cur.R+1, 0, "", nil
			continue
		}
		return false, nil
	}
	return true, nil
}

// Sync implements adapter.Adapter: it makes one request, for one page of one
// kind's route, and returns its observations.
func (a *Adapter) Sync(ctx context.Context, p adapter.SyncParams) (res adapter.SyncResult, err error) {
	cfg, base, err := parseConfig(p.Config)
	if err != nil {
		return adapter.SyncResult{}, err
	}
	var cur cursor
	if p.Cursor != "" {
		if len(p.Cursor) > maxCursorBytes {
			return adapter.SyncResult{}, invalid("bad cursor")
		}
		if err := json.Unmarshal([]byte(p.Cursor), &cur); err != nil || cur.K < 0 || cur.R < 0 || cur.C < 0 {
			return adapter.SyncResult{}, invalid("bad cursor")
		}
	}
	for _, e := range p.EnabledKinds {
		if !slices.ContainsFunc(a.m.kinds, func(k *kind) bool { return k.full == string(e) }) {
			return adapter.SyncResult{}, invalid("enabled kind %q is not a kind of the mapping", clip(string(e)))
		}
	}
	pl := a.plan(p.EnabledKinds)
	done, err := a.settle(&cur, cfg, pl)
	if err != nil {
		return adapter.SyncResult{}, err
	}
	var obs adapter.Observations
	if !done {
		k, r := a.m.kinds[cur.K], a.m.kinds[cur.K].routes[cur.R]
		ctx, span := tracer.Start(ctx, "openapi.sync "+k.full, trace.WithAttributes(attrKind.String(k.full), attrRoute.String(r.method+" "+r.path)))
		defer func() {
			if err != nil {
				telemetry.Fail(ctx, span, telemetry.Logger(pkgName), "openapi sync page failed", err, attrKind.String(k.full), attrRoute.String(r.method+" "+r.path))
			}
			span.End()
		}()
		f := newFetcher(base, a.HTTP, a.token(cfg), a.Now)
		f.maxBody = a.maxBody
		obs, err = a.page(ctx, f, cfg, base, &cur, k, r, pl)
		if err != nil {
			return adapter.SyncResult{}, err
		}
		if done, err = a.settle(&cur, cfg, pl); err != nil {
			return adapter.SyncResult{}, err
		}
	}
	if done {
		return adapter.SyncResult{Observations: obs, Done: true, CompleteSync: a.complete(&cur, pl)}, nil
	}
	b, err := json.Marshal(cur)
	if err != nil || len(b) > maxCursorBytes {
		return adapter.SyncResult{}, invalid("the parameter values read so far do not fit in a cursor")
	}
	return adapter.SyncResult{Observations: obs, NextCursor: string(b)}, nil
}

func (a *Adapter) token(cfg *Config) string {
	if cfg.TokenEnv == "" {
		return ""
	}
	return a.Getenv(cfg.TokenEnv)
}

// complete lists the kinds the sync read to their last page.
func (a *Adapter) complete(cur *cursor, pl plan) *modelv1alpha1.CompleteSync {
	cs := &modelv1alpha1.CompleteSync{}
	for _, k := range a.m.kinds {
		if pl.emit[k] && !slices.Contains(cur.Failed, k.name) {
			cs.Kinds = append(cs.Kinds, k.full)
		}
	}
	return cs
}

// page requests the cursor's page and turns its items into observations. It
// moves the cursor to the next page. A refused request stops the kind.
func (a *Adapter) page(ctx context.Context, f *fetcher, cfg *Config, base *url.URL, cur *cursor, k *kind, r *route, pl plan) (adapter.Observations, error) {
	cs, err := a.combos(r, cur, cfg)
	if err != nil {
		return nil, err
	}
	u, err := a.requestURL(base, r, cs[cur.C], cur.Next)
	if err != nil {
		var v *violation
		if errors.As(err, &v) {
			a.stop(ctx, k, cur, v)
			return nil, nil
		}
		return nil, err
	}
	resp, err := f.get(ctx, r, u)
	if err != nil {
		var v *violation
		if errors.As(err, &v) {
			a.stop(ctx, k, cur, v)
			return nil, nil
		}
		return nil, err
	}
	var body any
	if err := json.Unmarshal(resp.body, &body); err != nil {
		return nil, &adapter.Error{Code: adapter.CodeUpstream, Message: r.method + " " + r.path + ": the response is not JSON"}
	}
	items, ok := itemsOf(body, r)
	if !ok {
		return nil, &adapter.Error{Code: adapter.CodeUpstream, Message: r.method + " " + r.path + ": the response has no list of items"}
	}
	evidence := redact(u.String())
	var obs adapter.Observations
	dropped := map[string]int{}
	itemsRead.Add(ctx, int64(len(items)), metric.WithAttributes(attrKind.String(k.full)))
	for _, it := range items {
		a.collect(cur, k, it)
		if !pl.emit[k] {
			continue
		}
		ob, d, err := a.observe(ctx, k, r, cfg, it, resp.sent, evidence)
		if err != nil {
			return nil, &adapter.Error{Code: adapter.CodeInternal, Message: err.Error()}
		}
		for label, n := range d {
			dropped[label] += n
		}
		if ob != nil {
			obs = append(obs, ob)
		}
	}
	observationsSent.Add(ctx, int64(len(obs)), metric.WithAttributes(attrKind.String(k.full)))
	for label, n := range dropped {
		fieldsDropped.Add(ctx, int64(n), metric.WithAttributes(attrKind.String(k.full), attrField.String(label)))
		if a.OnDropped != nil {
			a.OnDropped(k.full, label, n)
		}
	}
	next, v := nextPage(f, r, u, body, resp)
	if v != nil {
		a.stop(ctx, k, cur, v)
		return obs, nil
	}
	if h := pageHash(next); next == "" || slices.Contains(cur.Seen, h) {
		cur.C, cur.Next, cur.Seen = cur.C+1, "", nil
	} else {
		cur.Next, cur.Seen = next, append(cur.Seen, h)
	}
	return obs, nil
}

// pageHash is a short fingerprint of a page token or URL.
func pageHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

// collect records the values other kinds' routes take as parameters.
func (a *Adapter) collect(cur *cursor, k *kind, item map[string]any) {
	for _, p := range k.provides {
		for _, v := range p.get(item) {
			s, ok := scalarString(v)
			if !ok {
				continue
			}
			key := valKey(k.name, p)
			if !slices.Contains(cur.Vals[key], s) {
				if cur.Vals == nil {
					cur.Vals = map[string][]string{}
				}
				cur.Vals[key] = append(cur.Vals[key], s)
			}
		}
	}
}

// stop ends a kind's sync after a refused request: it is logged with the
// reason and the URL without its query or userinfo, counted, and left out of
// the sync's completeness, so nothing is closed on a partial read.
func (a *Adapter) stop(ctx context.Context, k *kind, cur *cursor, v *violation) {
	telemetry.Logger(pkgName).WarnContext(ctx, "openapi: kind sync stopped",
		string(attrKind), k.full, string(attrReason), v.reason, "url", v.url)
	kindsStopped.Add(ctx, 1, metric.WithAttributes(attrKind.String(k.full), attribute.String(string(attrReason), v.reason)))
	// A kind that takes its parameters from this one was not read in full
	// either, so the sync is not complete for it, directly or transitively.
	failed := map[*kind]bool{k: true}
	for _, d := range a.m.kinds {
		for _, r := range d.routes {
			if r.listParam >= 0 && failed[r.params[r.listParam].from] {
				failed[d] = true
			}
		}
	}
	for _, d := range a.m.kinds {
		if failed[d] && !slices.Contains(cur.Failed, d.name) {
			cur.Failed = append(cur.Failed, d.name)
		}
	}
}

// itemsOf finds the list of item objects in a response.
func itemsOf(body any, r *route) ([]map[string]any, bool) {
	var list []any
	if len(r.items) == 0 {
		list, _ = body.([]any)
	} else if vs := r.items.get(body); len(vs) == 1 {
		list, _ = vs[0].([]any)
	}
	if list == nil {
		return nil, false
	}
	out := make([]map[string]any, 0, len(list))
	for _, v := range list {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out, true
}

// requestURL builds the URL of a page. A next that is a URL (from a Link
// header or a response field) is used as it is, and checked by get.
func (a *Adapter) requestURL(base *url.URL, r *route, vals map[string]string, next string) (*url.URL, error) {
	pg := r.paging
	if next != "" && (pg.GetStyle() == configv1alpha1.PagingStyle_PAGING_STYLE_LINK_HEADER || pg.GetStyle() == configv1alpha1.PagingStyle_PAGING_STYLE_NEXT_URL) {
		u, err := url.Parse(next)
		if err != nil {
			return nil, &violation{reason: reasonOrigin, url: "(unparsable URL)"}
		}
		return u, nil
	}
	for _, v := range vals {
		if v == "" || v == "." || v == ".." {
			return nil, invalid("a parameter value read from the source is not a usable path segment")
		}
	}
	path := placeholder.ReplaceAllStringFunc(r.path, func(m string) string {
		return url.PathEscape(vals[m[1:len(m)-1]])
	})
	u, err := url.Parse(base.String() + path)
	if err != nil {
		return nil, invalid("route %s: %v", clip(r.path), err)
	}
	q := url.Values{}
	if pg.GetSize() > 0 {
		q.Set(pg.GetSizeParam(), fmt.Sprint(pg.GetSize()))
	}
	if next != "" && pg.GetStyle() == configv1alpha1.PagingStyle_PAGING_STYLE_TOKEN {
		q.Set(pg.GetParam(), next)
	}
	u.RawQuery = q.Encode()
	return u, nil
}

// nextPage returns the token or URL of the next page, "" for the last. A URL
// is resolved against the page's own and checked here, so a link to another
// origin stops the sync before it is ever stored in a cursor.
func nextPage(f *fetcher, r *route, from *url.URL, body any, resp *response) (string, *violation) {
	var ref string
	switch r.paging.GetStyle() {
	case configv1alpha1.PagingStyle_PAGING_STYLE_LINK_HEADER:
		ref = nextLink(resp.link)
	case configv1alpha1.PagingStyle_PAGING_STYLE_NEXT_URL, configv1alpha1.PagingStyle_PAGING_STYLE_TOKEN:
		if vs := r.next.get(body); len(vs) == 1 {
			ref, _ = vs[0].(string)
		}
	}
	if ref == "" || r.paging.GetStyle() == configv1alpha1.PagingStyle_PAGING_STYLE_TOKEN {
		return ref, nil
	}
	u, err := from.Parse(ref)
	if err != nil {
		return "", &violation{reason: reasonOrigin, url: "(unparsable URL)"}
	}
	if v := f.checkURL(u); v != nil {
		return "", v
	}
	return u.String(), nil
}
