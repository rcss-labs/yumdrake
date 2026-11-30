package ecsservice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
)

// The URL check of verify. It asks one URL from the runner, on every poll, and
// is safe to point at a name the job's author wrote but must never be turned
// against the runner's own host or the cloud's metadata service:
//
//   - Every address a name resolves to is checked before a connection is made,
//     and the connection goes to the very address that was checked (the name is
//     resolved once per connection, by this code, not again by the HTTP stack),
//     so a DNS answer that changes between a check and a connect cannot send the
//     request elsewhere. The dialer re-checks the address it actually connects
//     to. Refused: loopback, link-local (169.254.0.0/16, fe80::/10), the
//     unspecified address, multicast, and the same addresses written as
//     IPv4-mapped or NAT64 (64:ff9b::/96) IPv6. Private ranges (10/8, 172.16/12,
//     192.168/16, fc00::/7) are allowed: internal services are a legitimate target.
//   - A redirect is followed only within the same host name, at most 5 times.
//   - No credentials, cookies or proxy are used, the request has a 10 second
//     timeout, and at most 1 MiB of the body is read. The body is never logged.

const (
	urlTimeout    = 10 * time.Second
	urlBodyLimit  = 1 << 20
	urlMaxRedirs  = 5
	urlUserAgent  = "yumdrake-verify"
	refusedReason = "the URL resolves to an address verify may not call"
)

// urlNetwork is how the URL check reaches the network. Production code leaves
// it at its zero value; only tests in this package set the fields.
type urlNetwork struct {
	// lookup resolves a host name; nil means the system resolver.
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// allowLoopback lets the check call loopback addresses, so a test can reach
	// an httptest server. There is no way to set it from configuration.
	allowLoopback bool
}

// urlProbe is the URL check of one verify step.
type urlProbe struct {
	url          string
	expectStatus int
	expectText   string
	net          urlNetwork
}

// urlVerdict is what one request to the URL showed.
type urlVerdict struct {
	healthy bool
	// fatal says the URL must not be called at all: waiting will not help.
	fatal  bool
	reason string
	detail string
	// note describes a healthy answer for the log: status and whether the text was found.
	note string
}

// prepareURL finds the URL check of a verify step in the run's plan, where
// its placeholders are filled in. A service without ECS fields is checked by
// URL only.
func (l *leg) prepareURL() *queue.Outcome {
	var plan manifest.StepPlan
	for _, p := range l.service.Steps {
		if p.Name == l.task.Step.Name {
			plan = p
		}
	}
	if plan.URL != "" {
		status := plan.ExpectStatus
		if status == 0 {
			status = http.StatusOK
		}
		l.probe = &urlProbe{url: plan.URL, expectStatus: status, expectText: plan.ExpectText, net: l.x.d.urlNet}
	}
	if l.service.ECSService == "" {
		if l.probe == nil {
			l.env.Log("error", "The service has no ECS fields and the step has no url: there is nothing to check.")
			return l.stopped("failed", "verify has nothing to check: the service has no ECS fields and the step names no url", "")
		}
		l.urlOnly = true
	}
	return nil
}

// forbiddenError is an address the check may not call.
type forbiddenError struct{ why string }

func (e *forbiddenError) Error() string { return "address refused: " + e.why }

// forbiddenAddress says why verify may not call addr, or "" when it may.
func forbiddenAddress(addr netip.Addr, allowLoopback bool) string {
	addr = addr.WithZone("").Unmap()
	if addr.Is6() {
		// NAT64 (64:ff9b::/96) carries an IPv4 address in its last four bytes.
		if b := addr.As16(); b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && allZero(b[4:12]) {
			return forbiddenAddress(netip.AddrFrom4([4]byte(b[12:16])), allowLoopback)
		}
	}
	switch {
	case addr.IsUnspecified(), addr.Is4() && addr.As4()[0] == 0:
		return "an unspecified address"
	case addr.IsLoopback():
		if allowLoopback {
			return ""
		}
		return "a loopback address"
	case addr.IsLinkLocalUnicast(), addr.IsLinkLocalMulticast():
		return "a link-local address"
	case addr.IsMulticast():
		return "a multicast address"
	}
	return ""
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// resolve returns the addresses of host: itself when it is one, else the
// lookup's answer.
func (n urlNetwork) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr}, nil
	}
	if n.lookup != nil {
		return n.lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// dialContext resolves the host, refuses the connection when any address it
// resolves to is forbidden, and connects to the checked addresses themselves.
func (n urlNetwork) dialContext(ctx context.Context, _, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addrs, err := n.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("no address for %s", host)
	}
	for _, addr := range addrs {
		if why := forbiddenAddress(addr, n.allowLoopback); why != "" {
			return nil, &forbiddenError{why}
		}
	}
	dialer := net.Dialer{
		Timeout: 5 * time.Second,
		// The last line of defence: whatever address is about to be connected is checked again.
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			addr, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			if why := forbiddenAddress(addr, n.allowLoopback); why != "" {
				return &forbiddenError{why}
			}
			return nil
		},
	}
	var last error
	for _, addr := range addrs {
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(addr.WithZone("").String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}

func (n urlNetwork) client(first *url.URL) *http.Client {
	return &http.Client{
		Timeout: urlTimeout,
		Transport: &http.Transport{
			Proxy:                  nil, // never the environment's proxy
			DialContext:            n.dialContext,
			DisableKeepAlives:      true,
			TLSHandshakeTimeout:    urlTimeout,
			ResponseHeaderTimeout:  urlTimeout,
			MaxResponseHeaderBytes: 64 << 10,
		},
		// No Jar: cookies are never kept between requests.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !strings.EqualFold(req.URL.Hostname(), first.Hostname()) {
				return http.ErrUseLastResponse // the redirect itself is the answer
			}
			if len(via) > urlMaxRedirs {
				return fmt.Errorf("more than %d redirects", urlMaxRedirs)
			}
			return nil
		},
	}
}

// shown is the URL without credentials, query and fragment, which may carry secrets.
func shown(u *url.URL) string {
	c := *u
	c.User, c.RawQuery, c.Fragment = nil, "", ""
	return c.String()
}

// check makes one request and judges the answer.
func (p *urlProbe) check(ctx context.Context) urlVerdict {
	u, err := url.Parse(p.url)
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https"):
		return urlVerdict{fatal: true, reason: "the URL cannot be checked: only http and https URLs with a host are"}
	case u.User != nil:
		return urlVerdict{fatal: true, reason: "the URL carries credentials; verify sends none, so remove them from the URL"}
	}
	target := shown(u)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return urlVerdict{fatal: true, reason: "the URL cannot be checked: " + target}
	}
	req.Header.Set("User-Agent", urlUserAgent)
	resp, err := p.net.client(u).Do(req)
	if err != nil {
		var refused *forbiddenError
		if errors.As(err, &refused) {
			return urlVerdict{fatal: true, reason: refusedReason, detail: target + " resolves to " + refused.why}
		}
		return urlVerdict{reason: "could not reach " + target + ": " + networkClass(err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != p.expectStatus {
		return urlVerdict{reason: fmt.Sprintf("%s answered %d, expected %d", target, resp.StatusCode, p.expectStatus)}
	}
	if p.expectText == "" {
		return urlVerdict{healthy: true, note: fmt.Sprintf("%s answered %d", target, resp.StatusCode)}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, urlBodyLimit))
	if err != nil {
		return urlVerdict{reason: "could not read the answer of " + target + ": " + networkClass(err)}
	}
	if !bytes.Contains(body, []byte(p.expectText)) {
		return urlVerdict{reason: fmt.Sprintf("%s answered %d but its first 1 MiB does not contain the expected text", target, resp.StatusCode)}
	}
	return urlVerdict{healthy: true, note: fmt.Sprintf("%s answered %d, text found", target, resp.StatusCode)}
}

// networkClass names a failed request in a few words, without addresses or
// anything the remote side wrote.
func networkClass(err error) string {
	var dns *net.DNSError
	var op *net.OpError
	switch {
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return "timed out"
	case errors.As(err, &dns):
		return "no such host"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case strings.Contains(err.Error(), "redirects"):
		return "too many redirects"
	case strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:"):
		return "TLS error"
	case errors.As(err, &op):
		return "connection failed"
	}
	return "request failed"
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}
