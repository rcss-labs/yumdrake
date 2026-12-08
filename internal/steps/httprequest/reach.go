package httprequest

import (
	"errors"
	"net"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/safenet"
)

// What a refused address reads like: the same words the plan uses, so a person
// who saw the approval sees the same reason at send time. Which kind of address
// was refused is not told, as it would map the runner's network.
const (
	refusedAddress = "the URL resolves to an address http-request may not call"
	refusedPrivate = "the URL resolves to a private address; the operator can allow it with YUMDRAKE_HTTP_REQUEST_ALLOW"
	refusedPolicy  = "the URL is not allowed by the runner's settings"
)

// notSent is an error of the send function: the request was never written to a
// connection, so the other system cannot have seen it. Its text is stored with
// the failed operation, so it holds no URL query and nothing the other side wrote.
type notSent struct{ reason string }

func (e *notSent) Error() string { return e.reason }

// couldNotReach words a request that never went out: a refused address says so,
// every other failure reads "could not reach <url>". A refused connection, a
// timeout and every other failure to connect read the same, so the text does not
// tell a closed port from a filtered one to whoever wrote the URL; only a name
// that does not exist and a TLS failure, which the author can act on, are told
// apart. It never holds Go's own error text, which quotes the full URL.
func couldNotReach(target string, err error) string {
	var dns *net.DNSError
	var forbidden *safenet.ForbiddenError
	var policy *safenet.PolicyError
	text := err.Error()
	switch {
	case errors.As(err, &forbidden):
		if forbidden.Why == "a private address" {
			return refusedPrivate
		}
		return refusedAddress
	case errors.As(err, &policy):
		return refusedPolicy
	case errors.As(err, &dns):
		return "could not reach " + target + ": no such host"
	case strings.Contains(text, "tls:") || strings.Contains(text, "x509:") || strings.Contains(text, "HTTP response to HTTPS client"):
		return "could not reach " + target + ": TLS error"
	}
	return "could not reach " + target
}
