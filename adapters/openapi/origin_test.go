package openapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"
)

const (
	userinfoCanary = "pw-canary-91d4"
	queryCanary    = "q-canary-77e0"
)

// origin scenarios: server A is the base URL, B is somewhere else. B must get
// no request at all, so no token, and the Service kind's sync stops while the
// Team kind that came first completes.
func TestAResponseURLThatLeavesTheBaseOriginStopsTheKindAndTheOtherHostGetsNothing(t *testing.T) {
	t.Parallel()
	for i, c := range []struct {
		name   string
		reason string
		// tls makes A an https server and B plain http.
		tls   bool
		style string
		// a returns A's reply to /services given B's URL.
		a func(w http.ResponseWriter, r *http.Request, other string)
		// cursor, if set, is fed to Sync in place of a first page's.
		cursor func(other string) string
	}{
		{
			name: "a paging Link to another host", reason: reasonOrigin,
			a: func(w http.ResponseWriter, r *http.Request, other string) {
				w.Header().Set("Link", "<"+withUserinfo(other)+"/services?page=2&token="+queryCanary+`>; rel="next"`)
				writeBody(w, `{"data":[{"id":1,"name":"a"}]}`)
			},
		},
		{
			name: "a next URL in the body to another host", reason: reasonOrigin, style: "next_url",
			a: func(w http.ResponseWriter, r *http.Request, other string) {
				writeBody(w, `{"data":[{"id":1,"name":"a"}],"next":"`+other+`/services?token=`+queryCanary+`"}`)
			},
		},
		{
			name: "a Link that downgrades https to http", reason: reasonDowngrade, tls: true,
			a: func(w http.ResponseWriter, r *http.Request, other string) {
				w.Header().Set("Link", "<"+other+"/services?page=2&token="+queryCanary+`>; rel="next"`)
				writeBody(w, `{"data":[{"id":1,"name":"a"}]}`)
			},
		},
		{
			name: "a cross-origin redirect", reason: reasonOrigin,
			a: func(w http.ResponseWriter, r *http.Request, other string) {
				http.Redirect(w, r, withUserinfo(other)+"/loot?token="+queryCanary, http.StatusFound)
			},
		},
		{
			name: "an https to http redirect", reason: reasonDowngrade, tls: true,
			a: func(w http.ResponseWriter, r *http.Request, other string) {
				http.Redirect(w, r, other+"/loot?token="+queryCanary, http.StatusTemporaryRedirect)
			},
		},
		{
			name: "a cursor that names another host", reason: reasonOrigin,
			a: func(w http.ResponseWriter, r *http.Request, other string) {
				writeBody(w, `{"data":[]}`)
			},
			cursor: func(other string) string {
				return `{"k":1,"n":"` + withUserinfo(other) + `/services?token=` + queryCanary + `"}`
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ns := fmt.Sprintf("io.test.origin%d", i)
			other := newSvc(t, func(w http.ResponseWriter, r *http.Request) { writeBody(w, `{"data":[]}`) })
			var aURL string
			var client *http.Client
			handler := func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/teams" {
					writeBody(w, `{"data":[{"id":"t1","name":"Payments"}]}`)
					return
				}
				c.a(w, r, other.URL)
			}
			if c.tls {
				srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler(w, r) }))
				t.Cleanup(srv.Close)
				aURL, client = srv.URL, srv.Client()
			} else {
				s := newSvc(t, handler)
				aURL, client = s.URL, s.Client()
			}
			mapping := svcMapping(ns)
			if c.style == "next_url" {
				mapping = strings.Replace(mapping, "paging: {style: link_header}", "paging: {style: next_url, next: next}", 1)
			}
			a := openDir(t, adapterDir(t, mapping, svcSpec), func(a *Adapter) { a.HTTP = client })
			cfg := Config{BaseURL: aURL, TokenEnv: "TEST_TOKEN"}
			var (
				kinds []string
				err   error
			)
			if c.cursor != nil {
				res, e := a.Sync(t.Context(), syncParams(cfg, c.cursor(other.URL)))
				err, kinds = e, res.CompleteSync.GetKinds()
				if !res.Done {
					t.Errorf("Sync after a refused cursor: done = false, want the sync to finish")
				}
			} else {
				_, res := syncAll(t, a, cfg)
				kinds = res.CompleteSync.GetKinds()
			}
			if err != nil {
				t.Fatalf("Sync = %v; a refused URL stops the kind, not the sync", err)
			}
			if got := other.requests(); len(got) != 0 {
				t.Errorf("the other host got %d requests (first: %s %s, Authorization %q), want none",
					len(got), got[0].Method, got[0].URL, got[0].Header.Get("Authorization"))
			}
			if len(kinds) != 1 || kinds[0] != ns+":Team" {
				t.Errorf("complete kinds = %v, want only %s: the stopped kind is not complete", kinds, ns+":Team")
			}
			if n := counter(t, "bearing.openapi.kind.stopped", attrKind.String(ns+":Service"), attribute.String("bearing.reason", c.reason)); n != 1 {
				t.Errorf("stopped-sync count for %s = %d, want 1", c.reason, n)
			}
			text := logs.all()
			if !strings.Contains(text, "kind sync stopped") || !strings.Contains(text, ns+":Service") {
				t.Errorf("no log line says the %s sync stopped", ns+":Service")
			}
			for _, secret := range []string{userinfoCanary, queryCanary, testToken} {
				if strings.Contains(text, secret) {
					t.Errorf("a log line holds %q: the URL's userinfo, query and the token must stay out", secret)
				}
			}
		})
	}
}

func withUserinfo(u string) string {
	return strings.Replace(u, "://", "://user:"+userinfoCanary+"@", 1)
}

func TestTheTokenGoesToTheBaseOriginAndASameOriginRedirectIsFollowed(t *testing.T) {
	t.Parallel()
	srv := newSvc(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/teams" {
			http.Redirect(w, r, "/teams-moved", http.StatusMovedPermanently)
			return
		}
		writeBody(w, `{"data":[{"id":"t1"}]}`)
	})
	a := openDir(t, adapterDir(t, svcMapping("io.test.sameorigin"), svcSpec), func(a *Adapter) { a.HTTP = srv.Client() })
	obs, res := syncAll(t, a, Config{BaseURL: srv.URL, TokenEnv: "TEST_TOKEN"})
	if len(obs) == 0 || len(res.CompleteSync.GetKinds()) != 2 {
		t.Errorf("observations %d, complete %v; want the redirect followed", len(obs), res.CompleteSync.GetKinds())
	}
	for _, r := range srv.requests() {
		if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
			t.Errorf("%s %s sent Authorization %q, want the bearer token", r.Method, r.URL.Path, got)
		}
	}
}

func TestRedactDropsTheQueryAndUserinfo(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{ //nolint:gosec // G101: URLs with made-up userinfo
		"https://user:pw@host.example:8443/a/b?token=x#frag": "https://host.example:8443/a/b",
		"/relative?x=1": "(unparsable URL)",
		"://bad":        "(unparsable URL)",
	} {
		if got := redact(in); got != want {
			t.Errorf("redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckURLComparesSchemeHostAndPortAndRefusesUserinfo(t *testing.T) {
	t.Parallel()
	f := &fetcher{base: mustURL(t, "https://api.example.com")}
	for _, c := range []struct{ url, reason string }{
		{"https://api.example.com/x", ""},
		{"https://API.example.com:443/x?y=1", ""},
		{"/relative", reasonOrigin},
		{"https://api.example.com:8443/x", reasonOrigin},
		{"https://api.example.org/x", reasonOrigin},
		{"https://evil.api.example.com/x", reasonOrigin},
		{"http://api.example.com/x", reasonDowngrade},
		{"http://other.example.com/x", reasonDowngrade},
		{"https://u:p@api.example.com/x", reasonUserinfo},
	} {
		err := f.checkURL(mustURL(t, c.url))
		var v *violation
		switch {
		case c.reason == "" && err != nil:
			t.Errorf("checkURL(%s) = %v, want it allowed", c.url, err)
		case c.reason != "" && !errors.As(err, &v):
			t.Errorf("checkURL(%s) = %v, want a %s violation", c.url, err, c.reason)
		case c.reason != "" && v.reason != c.reason:
			t.Errorf("checkURL(%s) reason = %s, want %s", c.url, v.reason, c.reason)
		}
		if err != nil && (strings.Contains(err.Error(), "u:p") || strings.Contains(err.Error(), "y=1")) {
			t.Errorf("checkURL(%s) error %q holds the userinfo or query", c.url, err)
		}
	}
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
