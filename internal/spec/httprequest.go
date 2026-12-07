package spec

import (
	"net/url"
	"time"
)

// ActionHTTPRequest is the `use` value of a step that sends one HTTP request.
const ActionHTTPRequest = "http-request"

// Limits of an http-request step.
const (
	DefaultHTTPRequestTimeout = 30 * time.Second
	MaxHTTPRequestTimeout     = 5 * time.Minute
	MaxHTTPRequestHeaders     = 10
	MaxHTTPRequestSecrets     = 5
	MaxHTTPRequestBodyChars   = 6000
	MaxHTTPRequestHeaderValue = 1000
	// MaxHTTPRequestAnswerBytes is how much of the answer is read to judge it.
	MaxHTTPRequestAnswerBytes = 1 << 20
	// HTTPRequestUserAgent is the User-Agent the step sends.
	HTTPRequestUserAgent = "yumdrake-http-request"
)

// EffectiveHTTPRequestTimeout is the step's timeout, or the default when it is
// not set, never more than MaxHTTPRequestTimeout.
func (s Step) EffectiveHTTPRequestTimeout() time.Duration {
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultHTTPRequestTimeout
	}
	return min(timeout, MaxHTTPRequestTimeout)
}

// HTTPRequestMethods are the methods an http-request step may use. Each call
// returns a new slice.
func HTTPRequestMethods() []string {
	return []string{"POST", "PUT", "PATCH", "DELETE"}
}

// ShownURL is raw without credentials, query and fragment: what log lines,
// outcomes and the CLI show, since a query may carry a token. Input that is not
// an absolute URL gives "the address".
func ShownURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "the address"
	}
	return (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: parsed.Path}).String()
}
