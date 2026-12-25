package spec

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFetchRefusesAURLWithUserinfoOrAQueryStringWithoutEchoingIt(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"https://user:hunter2-canary@example.test/spec.json",
		"https://example.test/spec.json?token=hunter2-canary",
		"https://example.test/spec.json?",
		"https://example.test/spec.json#hunter2-canary",
		"http://example.test/spec.json", // not loopback
		"ftp://example.test/spec.json",
		"ftp://user:hunter2-canary@example.test/spec.json",
		"HTTPS://user:hunter2-canary@example.test/spec.json",
		"Http://example.test/spec.json?token=hunter2-canary",
	} {
		_, err := Fetch(t.Context(), http.DefaultClient, raw, "", func(string) string { return "" })
		if err == nil {
			t.Errorf("Fetch(%q) = nil, want a refusal before any request", raw)
			continue
		}
		if strings.Contains(err.Error(), "hunter2-canary") {
			t.Errorf("Fetch(%q) error %q echoes the URL's secret", raw, err)
		}
	}
}

func TestFetchSendsTheTokenNamedOnTheCommandLineToTheURLsOriginOnly(t *testing.T) {
	t.Parallel()
	var got string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer other.Close()
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, other.URL+"/spec.json", http.StatusFound)
			return
		}
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"openapi":"3.0.0"}`))
	}))
	defer srv.Close()
	env := func(k string) string {
		if k == "SPEC_TOKEN" {
			return "tok-123"
		}
		return ""
	}
	b, err := Fetch(t.Context(), srv.Client(), srv.URL+"/spec.json", "SPEC_TOKEN", env)
	if err != nil || string(b) != `{"openapi":"3.0.0"}` || auth != "Bearer tok-123" {
		t.Errorf("Fetch = %q, %v with Authorization %q; want the body and a bearer token", b, err, auth)
	}
	if _, err := Fetch(t.Context(), srv.Client(), srv.URL+"/moved", "SPEC_TOKEN", env); err == nil || got != "" {
		t.Errorf("a redirect to another origin gave error %v and the other origin saw Authorization %q; want a refusal and none", err, got)
	}
	if _, err := Fetch(t.Context(), srv.Client(), srv.URL+"/spec.json", "UNSET", env); err == nil || !strings.Contains(err.Error(), "UNSET") {
		t.Errorf("Fetch with an unset token variable = %v, want an error naming it", err)
	}
}

func TestFetchStopsAtTheSizeLimitAndTheTimeout(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			<-r.Context().Done() // the client gives up first
			return
		}
		_, _ = w.Write([]byte(strings.Repeat("x", 100)))
	}))
	defer srv.Close()
	noEnv := func(string) string { return "" }
	if _, err := fetch(t.Context(), srv.Client(), srv.URL+"/big", "", noEnv, 99); err == nil || !strings.Contains(err.Error(), "larger than 99") {
		t.Errorf("a 100 byte body with a 99 byte limit = %v, want a size error", err)
	}
	if _, err := fetch(t.Context(), srv.Client(), srv.URL+"/big", "", noEnv, 100); err != nil {
		t.Errorf("a body at the limit = %v, want none", err)
	}
	cl := *srv.Client()
	cl.Timeout = 50 * time.Millisecond
	if _, err := Fetch(t.Context(), &cl, srv.URL+"/slow", "", noEnv); err == nil {
		t.Error("a response slower than the client's timeout was accepted")
	}
	if NewHTTPClient().Timeout != FetchTimeout {
		t.Errorf("the default client has no timeout of %v", FetchTimeout)
	}
}

func TestFetchReadsAFileAndRefusesATokenForIt(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := Fetch(t.Context(), nil, path, "", nil); err != nil || string(b) != `{}` {
		t.Errorf("Fetch(file) = %q, %v", b, err)
	}
	if _, err := Fetch(t.Context(), nil, path, "TOKEN", nil); err == nil {
		t.Error("a token for a file was accepted")
	}
}

func TestFetchReportsABadStatusAndAnUnreachableServerWithoutTheQuery(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	noEnv := func(string) string { return "" }
	if _, err := Fetch(t.Context(), srv.Client(), srv.URL+"/spec.json", "", noEnv); err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Errorf("Fetch of a 404 = %v, want its status", err)
	}
	url := srv.URL + "/spec.json"
	srv.Close()
	if _, err := Fetch(t.Context(), srv.Client(), url, "", noEnv); err == nil || strings.Contains(err.Error(), "127.0.0.1:") && strings.Contains(err.Error(), "Get ") {
		t.Errorf("Fetch of a closed server = %v, want an error without the client's own URL text", err)
	}
	if !isURL("https://x") || !isURL("http://x") || isURL("./spec.json") {
		t.Error("isURL misreads a source")
	}
	for _, ok := range []string{"https://example.test/s.json", "http://127.0.0.1:8080/s.json", "http://[::1]/s.json"} {
		if _, err := checkSourceURL(ok); err != nil {
			t.Errorf("checkSourceURL(%q) = %v, want none", ok, err)
		}
	}
}

func TestFetchNeverEchoesAMalformedRedirectLocation(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "%zz?ticket=secret-ticket")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	_, err := Fetch(t.Context(), srv.Client(), srv.URL+"/spec.json", "", func(string) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "Location header") || strings.Contains(err.Error(), "secret-ticket") {
		t.Errorf("Fetch = %v, want the Location failure without its query", err)
	}
}
