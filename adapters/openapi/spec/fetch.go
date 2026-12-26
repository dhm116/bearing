package spec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"bearing.example/pkg/telemetry"
)

// FetchTimeout bounds one fetch of a spec.
const FetchTimeout = 30 * time.Second

// NewHTTPClient returns the client `init` fetches with: traced with otelhttp
// (ADR 3) and bounded by FetchTimeout.
func NewHTTPClient() *http.Client {
	return &http.Client{Timeout: FetchTimeout, Transport: telemetry.NewHTTPTransport(http.DefaultTransport)}
}

// isURL reports whether a --spec argument is a URL rather than a path. The
// scheme is read case-insensitively, so HTTPS://user:pw@host is a URL, refused
// by checkSourceURL, and never taken for a path that an error would echo.
func isURL(source string) bool {
	l := strings.ToLower(source)
	if strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") {
		return true
	}
	// Any other scheme with a host (ftp://user:pw@host/x) is a URL too, so
	// checkSourceURL refuses it and no error echoes it as a path.
	u, err := url.Parse(source)
	return err == nil && u.Scheme != "" && u.Host != ""
}

// checkSourceURL refuses a spec URL that could carry a credential: userinfo
// or a query string. The credential goes in an environment variable instead.
// It also wants https, or http to a loopback address. The URL is never echoed.
func checkSourceURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return nil, errors.New("the spec URL is not a URL")
	case u.User != nil:
		return nil, errors.New("the spec URL has userinfo; name an environment variable with --token-env instead")
	case u.RawQuery != "" || u.ForceQuery:
		return nil, errors.New("the spec URL has a query string, which may carry a credential; name an environment variable with --token-env instead")
	case u.Fragment != "":
		return nil, errors.New("the spec URL has a fragment")
	case u.Scheme == "https" && u.Host != "":
		return u, nil
	case u.Scheme == "http" && u.Hostname() != "":
		if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsLoopback() {
			return u, nil
		}
	}
	return nil, errors.New("the spec URL must be https (http only to a loopback address)")
}

// Fetch reads a spec from a URL, or from a file when source is not one. A
// token, read from the environment variable tokenEnv names with getenv, is
// sent as a bearer token to the URL's origin only: a redirect elsewhere is
// refused. The body is limited to MaxSpecBytes.
func Fetch(ctx context.Context, hc *http.Client, source, tokenEnv string, getenv func(string) string) ([]byte, error) {
	return fetch(ctx, hc, source, tokenEnv, getenv, MaxSpecBytes)
}

func fetch(ctx context.Context, hc *http.Client, source, tokenEnv string, getenv func(string) string, limit int64) ([]byte, error) {
	if !isURL(source) {
		if tokenEnv != "" {
			return nil, errors.New("--token-env is for a spec URL, not a file")
		}
		return ReadRegular(source, limit)
	}
	u, err := checkSourceURL(source)
	if err != nil {
		return nil, err
	}
	token := ""
	if tokenEnv != "" {
		if token = getenv(tokenEnv); token == "" {
			return nil, fmt.Errorf("--token-env %s is not set", tokenEnv)
		}
	}
	cl := *hc
	cl.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("stopped after 5 redirects")
		}
		if req.URL.Scheme != u.Scheme || req.URL.Host != u.Host {
			return errors.New("the spec URL redirects to another origin; fetch it from there")
		}
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), http.NoBody)
	if err != nil {
		return nil, errors.New("the spec URL is not a URL")
	}
	req.Header.Set("Accept", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := cl.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) { // its text holds the URL
			err = ue.Err
		}
		// net/http puts a malformed redirect's Location header, raw, in its text.
		if strings.HasPrefix(err.Error(), "failed to parse Location header") {
			err = errors.New("failed to parse the redirect's Location header")
		}
		return nil, fmt.Errorf("fetch %s: %w", redactSource(source), err)
	}
	defer func() { _ = resp.Body.Close() }() // only read
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: status %d", redactSource(source), resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", redactSource(source), err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("fetch %s: larger than %d bytes", redactSource(source), limit)
	}
	return b, nil
}
