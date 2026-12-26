package telemetry

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// NewHTTPTransport is otelhttp.NewTransport over base, except that the client
// span's url.full has no userinfo, query or fragment: a query can carry a
// continue token or whatever a source put in a next-page URL (C-SECRET-4). The
// request is sent unchanged. A nil base is http.DefaultTransport.
func NewHTTPTransport(base http.RoundTripper) *otelhttp.Transport {
	if base == nil {
		base = http.DefaultTransport
	}
	return otelhttp.NewTransport(cleanURL{base})
}

// cleanURL overwrites the url.full that otelhttp set before calling its base.
type cleanURL struct{ base http.RoundTripper }

func (c cleanURL) RoundTrip(r *http.Request) (*http.Response, error) {
	trace.SpanFromContext(r.Context()).SetAttributes(semconv.URLFull(clean(*r.URL)))
	return c.base.RoundTrip(r)
}

// clean is u without userinfo, query or fragment. u is a copy, so the
// request keeps its query.
func clean(u url.URL) string {
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

// ErrorWithoutQuery is err's text with a *url.Error's URL cleaned of userinfo,
// query and fragment; what wraps the *url.Error is dropped. Use it for any
// error from building or sending a request (C-SECRET-4).
func ErrorWithoutQuery(err error) string {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err.Error()
	}
	why := ue.Err.Error()
	// net/http puts a malformed redirect's Location header, raw, in its text.
	if strings.HasPrefix(why, "failed to parse Location header") {
		why = "failed to parse Location header"
	}
	u, perr := url.Parse(ue.URL)
	if perr != nil || u.Host == "" { // unparsable or relative: say nothing of it
		return ue.Op + ": " + why
	}
	return fmt.Sprintf("%s %q: %s", ue.Op, clean(*u), why)
}
