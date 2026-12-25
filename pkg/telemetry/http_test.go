package telemetry

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestHTTPTransportSpanCarriesNoQueryOrUserinfo(t *testing.T) {
	t.Parallel()
	for name, handler := range map[string]http.HandlerFunc{
		"answered": func(http.ResponseWriter, *http.Request) {},
		"error status": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		},
		"connection dropped": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var sent string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent = r.URL.RawQuery
				handler(w, r)
			}))

			// The span the client's context carries picks the tracer, so the
			// test needs no global provider.
			spans := tracetest.NewSpanRecorder()
			tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
			ctx, parent := tp.Tracer("test").Start(t.Context(), "parent")
			defer parent.End()

			u, err := url.Parse(srv.URL + "/api/v1/pods?continue=secret-token#frag")
			if err != nil {
				t.Fatal(err)
			}
			u.User = url.UserPassword("who", "secret-password")
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
			if err != nil {
				t.Fatal(err)
			}
			want := req.URL.String()
			tr := &http.Transport{}
			resp, err := NewHTTPTransport(tr).RoundTrip(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
			srv.Close() // waits for the handler, so sent is safe to read
			tr.CloseIdleConnections()

			if sent != "continue=secret-token" {
				t.Errorf("server got query %q, want continue=secret-token", sent)
			}
			if got := req.URL.String(); got != want {
				t.Errorf("request URL changed to %q, want %q", got, want)
			}
			ended := spans.Ended()
			if len(ended) != 1 {
				t.Fatalf("got %d ended spans, want 1", len(ended))
			}
			span := ended[0]
			var full []string
			for _, a := range span.Attributes() {
				if a.Key == "url.full" {
					full = append(full, a.Value.AsString())
				}
			}
			if wantFull := srv.URL + "/api/v1/pods"; len(full) != 1 || full[0] != wantFull {
				t.Errorf("url.full = %q, want one %q", full, wantFull)
			}
			// Nothing else on the span may carry them either.
			all := fmt.Sprint(span.Name(), span.Attributes(), span.Status(), span.Events())
			for _, leak := range []string{"secret-token", "secret-password", "frag"} {
				if strings.Contains(all, leak) {
					t.Errorf("span holds %q: %s", leak, all)
				}
			}
		})
	}
}

func TestHTTPTransportWithNoBaseSendsTheRequest(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := NewHTTPTransport(nil).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusTeapot {
		t.Errorf("got status %d, want %d", resp.StatusCode, http.StatusTeapot)
	}
}

func TestErrorWithoutQueryNamesTheEndpointOnly(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused")
	ue := &url.Error{Op: "Get", URL: "https://who:secret-password@h/p?continue=secret-token#frag", Err: refused} //nolint:gosec // G101: a fake, to prove it is dropped
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"url error":         {ue, `Get "https://h/p": refused`},
		"wrapped url error": {fmt.Errorf("list: %w", ue), `Get "https://h/p": refused`},
		"hostless url":      {&url.Error{Op: "Get", URL: "/p?continue=secret-token", Err: refused}, "Get: refused"},
		"other error":       {errors.New("unexpected EOF"), "unexpected EOF"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := ErrorWithoutQuery(tc.err); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The real client's text, so a change in net/http's wording is caught.
func TestErrorWithoutQueryDropsAMalformedRedirectLocation(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "%zz?continue=secret-token")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/p", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("got a response, want the redirect to fail")
	}
	got := ErrorWithoutQuery(err)
	if strings.Contains(got, "secret-token") || !strings.Contains(got, srv.URL+"/p") {
		t.Errorf("got %q, want the endpoint and no token", got)
	}
}
