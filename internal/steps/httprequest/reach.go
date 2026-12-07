package httprequest

import (
	"errors"
	"net"
	"strings"
)

// notSent is an error of the send function: the request was never written to a
// connection, so the other system cannot have seen it. Its text is stored with
// the failed operation, so it holds no URL query and nothing the other side wrote.
type notSent struct{ reason string }

func (e *notSent) Error() string { return e.reason }

// couldNotReach words a request that never went out. A refused connection, a
// timeout and every other failure to connect read the same, so the text does not
// tell a closed port from a filtered one to whoever wrote the URL; only a name
// that does not exist and a TLS failure, which the author can act on, are told
// apart. It never holds Go's own error text, which quotes the full URL.
func couldNotReach(target string, err error) string {
	var dns *net.DNSError
	text := err.Error()
	switch {
	case errors.As(err, &dns):
		return "could not reach " + target + ": no such host"
	case strings.Contains(text, "tls:") || strings.Contains(text, "x509:") || strings.Contains(text, "HTTP response to HTTPS client"):
		return "could not reach " + target + ": TLS error"
	}
	return "could not reach " + target
}
