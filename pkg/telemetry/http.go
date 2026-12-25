package telemetry

import (
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// NewHTTPTransport is otelhttp.NewTransport over base, except that the client
// span's url.full has no userinfo, query or fragment: a query can carry a
// continue token or whatever a source put in a next-page URL. The request is
// sent unchanged.
func NewHTTPTransport(base http.RoundTripper) *otelhttp.Transport {
	return otelhttp.NewTransport(cleanURL{base})
}

// cleanURL overwrites the url.full that otelhttp set before calling its base.
type cleanURL struct{ base http.RoundTripper }

func (c cleanURL) RoundTrip(r *http.Request) (*http.Response, error) {
	u := *r.URL // a copy: the request keeps its query
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	trace.SpanFromContext(r.Context()).SetAttributes(semconv.URLFull(u.String()))
	return c.base.RoundTrip(r)
}
