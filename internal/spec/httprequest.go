package spec

import (
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/safenet"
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

// httpRequestHeaderField prefixes the name of a header in the field names the
// problems and the plan use ("header X-Source").
const httpRequestHeaderField = "header "

// shortDuration writes a duration the way a job file does: "10m", not
// "10m0s".
func shortDuration(d time.Duration) string {
	text := d.String()
	if strings.HasSuffix(text, "m0s") {
		text = strings.TrimSuffix(text, "0s")
	}
	if strings.HasSuffix(text, "h0m") {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}

// httpRequestHTTPSWithSecrets is the problem of a plain-http address on a step
// that sends secrets.
const httpRequestHTTPSWithSecrets = "must be an https address when the step sends secrets"

// HTTPRequestURLProblem says what is wrong with the address of an http-request
// step, or "". Like WebhookURLProblem it names the problem as it would follow
// "url" ("url " + problem): the caller adds the field. It is the rule checked
// when the files are read for an address written out, and again for the
// address filled in. The address a host name resolves to is judged when the
// run is planned and again when the request is sent. sendsSecrets says the
// step has secrets, which are only ever sent over https.
func HTTPRequestURLProblem(raw string, sendsSecrets bool) string {
	if length := utf8.RuneCountInString(raw); length > MaxWebhookURLLength {
		return "is " + strconv.Itoa(length) + " characters, at most " + strconv.Itoa(MaxWebhookURLLength) + " are allowed"
	}
	if strings.IndexFunc(raw, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return "is not a valid address"
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "is not a valid address"
	}
	switch u.Scheme {
	case "https":
	case "http":
		if sendsSecrets {
			return httpRequestHTTPSWithSecrets
		}
	default:
		if sendsSecrets {
			return httpRequestHTTPSWithSecrets
		}
		return "must be an http or https address"
	}
	switch {
	case u.User != nil:
		return "cannot carry a user name or password"
	case u.Hostname() == "":
		return "has no host"
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return "cannot have a fragment"
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "points at localhost"
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if why := safenet.ForbiddenAddress(addr, false); why != "" {
			return "points at " + why
		}
		if safenet.PrivateAddress(addr) {
			return "points at a private address (reach a private network by a host name the operator allows)"
		}
	}
	return ""
}

// httpRequestHeaderName is what a header name may look like.
var httpRequestHeaderName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// httpRequestHeaderSetByYumdrake says whether Yumdrake sets the header itself
// (any case): the ones that frame the request or name its sender and every
// Proxy-* header, since no proxy is used.
func httpRequestHeaderSetByYumdrake(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "host", "content-length", "content-type", "transfer-encoding", "connection", "upgrade", "expect", "te", "trailer", "user-agent":
		return true
	}
	return strings.HasPrefix(lower, "proxy-")
}

// httpRequestHeaderCarriesCredential says whether the header (any case) is
// one that holds a credential, which belongs under secrets and never in
// headers, where it would be shown in the plan.
func httpRequestHeaderCarriesCredential(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "proxy-authorization", "cookie", "x-api-key", "x-auth-token":
		return true
	}
	return false
}
