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

func TestErrorWithoutURLDropsTheQuery(t *testing.T) {
	t.Parallel()
	ue := &url.Error{Op: "Get", URL: "https://h/p?continue=secret-token", Err: errors.New("refused")}
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"url error":         {ue, "Get: refused"},
		"wrapped url error": {fmt.Errorf("list: %w", ue), "Get: refused"},
		"other error":       {errors.New("unexpected EOF"), "unexpected EOF"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := ErrorWithoutURL(tc.err); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
