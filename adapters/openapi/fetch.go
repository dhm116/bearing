package openapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"bearing.example/pkg/adapter"
)

// defaultMaxResponse bounds one response.
const defaultMaxResponse = 64 << 20

// Violation reasons, which label the stopped-sync metric. They are a fixed
// set: none carries text from a response.
const (
	reasonOrigin    = "cross_origin"
	reasonDowngrade = "downgrade"
	reasonUserinfo  = "userinfo"
	reasonMethod    = "method"
)

// ErrViolation matches an error for a request the adapter refused to make:
// a URL that left the base URL's origin, or a method the adapter never uses.
var ErrViolation = errors.New("openapi: request refused")

// violation is a refused request. Its text has the reason and the URL
// without its query or userinfo.
type violation struct {
	reason string
	url    string
}

func (v *violation) Error() string {
	return "openapi: request refused (" + v.reason + ") " + v.url
}

func (v *violation) Is(target error) bool { return target == ErrViolation }

// redact returns raw as scheme://host/path, for logs and errors: never the
// query, the fragment or the userinfo, which may hold credentials. Text that
// is not a URL is not echoed.
func redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(unparsable URL)"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

// origin is a URL's scheme, host and port, with the scheme's default port
// filled in.
func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// fetcher makes the adapter's requests. Everything it sends is built here, so
// the method rule and the origin rule are enforced once.
type fetcher struct {
	base   *url.URL
	client *http.Client
	token  string
	now    func() time.Time
	// maxBody bounds a response; zero means defaultMaxResponse.
	maxBody int64
}

// newFetcher copies the client so the redirect rule applies to this adapter
// only, whatever the caller's client does.
func newFetcher(base *url.URL, hc *http.Client, token string, now func() time.Time) *fetcher {
	f := &fetcher{base: base, token: token, now: now}
	cl := *hc
	cl.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if v := f.checkURL(req.URL); v != nil {
			return v
		}
		return checkMethod(req.Method, via[0].Method == http.MethodPost)
	}
	f.client = &cl
	return f
}

// checkMethod is the read-only rule: GET and QUERY, and POST only when the
// route names it. Nothing else is ever sent.
func checkMethod(method string, namedPost bool) error {
	switch method {
	case http.MethodGet, "QUERY":
		return nil
	case http.MethodPost:
		if namedPost {
			return nil
		}
	}
	return &violation{reason: reasonMethod, url: "(" + clip(method) + ")"}
}

// checkURL refuses a URL that is not on the base URL's origin: another
// scheme, host or port, or any userinfo. An https base URL never meets http,
// which gets its own reason.
func (f *fetcher) checkURL(u *url.URL) *violation {
	switch {
	case f.base.Scheme == "https" && u.Scheme == "http":
		return &violation{reason: reasonDowngrade, url: redact(u.String())}
	case origin(u) != origin(f.base):
		return &violation{reason: reasonOrigin, url: redact(u.String())}
	case u.User != nil:
		return &violation{reason: reasonUserinfo, url: redact(u.String())}
	}
	return nil
}

// response is a page: the body and the headers that point at the next one.
type response struct {
	body []byte
	link http.Header
	sent time.Time
}

// get sends one request. The token goes only to the base URL's origin, and u
// is checked first, so another host gets neither a request nor a token.
func (f *fetcher) get(ctx context.Context, r *route, u *url.URL) (*response, error) {
	if v := f.checkURL(u); v != nil {
		return nil, v
	}
	if err := checkMethod(r.method, r.named); err != nil {
		return nil, err
	}
	var body io.Reader = http.NoBody
	if r.pb.GetRequestBody() != "" {
		body = strings.NewReader(r.pb.GetRequestBody())
	}
	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), body)
	if err != nil { // unreachable once the method and URL are checked above; kept so a hostile value can never leave req nil
		return nil, &adapter.Error{Code: adapter.CodeInvalidParams, Message: "request: " + redactErr(err)}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "bearing-adapter-openapi/"+Version)
	if r.pb.GetRequestBody() != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if f.token != "" {
		req.Header.Set("Authorization", "Bearer "+f.token)
	}
	sent := f.now()
	resp, err := f.client.Do(req)
	if err != nil {
		var v *violation
		if errors.As(err, &v) {
			return nil, v
		}
		return nil, &adapter.Error{Code: adapter.CodeUpstream, Message: "request: " + redactErr(err)}
	}
	defer func() { _ = resp.Body.Close() }() // only read
	limit := f.maxBody
	if limit == 0 {
		limit = defaultMaxResponse
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, &adapter.Error{Code: adapter.CodeUpstream, Message: "read response: " + redactErr(err)}
	}
	if int64(len(b)) > limit {
		return nil, &adapter.Error{Code: adapter.CodeUpstream, Message: fmt.Sprintf("response is larger than %d bytes", limit)}
	}
	if resp.StatusCode != http.StatusOK {
		// The body is not echoed: it is the source's text.
		msg := fmt.Sprintf("%s %s: status %d", r.method, redact(u.String()), resp.StatusCode)
		if resp.StatusCode == http.StatusUnauthorized {
			msg += " (check the token the source's token_env names)"
		}
		return nil, &adapter.Error{Code: adapter.CodeUpstream, Message: msg}
	}
	return &response{body: b, link: resp.Header, sent: sent}, nil
}

// redactErr is err's text without the URL a *url.Error carries, which holds
// the query.
func redactErr(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Op + ": " + ue.Err.Error()
	}
	return err.Error()
}

var linkNext = regexp.MustCompile(`<([^>]*)>\s*;[^,]*\brel="?next"?`)

// nextLink returns the rel="next" URL of the Link headers, or "".
func nextLink(h http.Header) string {
	for _, v := range h.Values("Link") {
		if m := linkNext.FindStringSubmatch(v); m != nil {
			return m[1]
		}
	}
	return ""
}
