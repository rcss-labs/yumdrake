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
	"time"

	"github.com/rcss-labs/yumdrake/internal/hostrules"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/safenet"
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
//     unspecified address, multicast, the cloud metadata IPv6 range
//     (fd00:ec2::/32), and the same addresses written as IPv4-mapped,
//     IPv4-compatible (::a.b.c.d), IPv4-translated (::ffff:0:a.b.c.d) or NAT64
//     (64:ff9b::/96) IPv6. Private ranges (10/8, 172.16/12, 192.168/16, the rest
//     of fc00::/7) are allowed: internal services are a legitimate target.
//   - The operator may narrow this further (Deps.VerifyURLDeny and
//     VerifyURLAllow): a host name that matches a deny entry, or an address in
//     a deny CIDR, is refused; with an allow list only matching hosts and
//     addresses are called. The CIDR rules apply to the address actually
//     connected, in the dialer, like the built-in refusals.
//   - A failed connection reads "could not reach <url>" whatever its cause, so
//     the text does not map the runner's network.
//   - A redirect is followed only within the same host name, at most 5 times.
//   - No credentials, cookies or proxy are used, the request has a 10 second
//     timeout, and at most 1 MiB of the body is read. The body is never logged.

const (
	urlTimeout    = 10 * time.Second
	urlBodyLimit  = 1 << 20
	urlMaxRedirs  = 5
	urlUserAgent  = "yumdrake-verify"
	refusedReason = "the URL resolves to an address verify may not call"
	// notAllowedReason is the text for a URL the operator's deny or allow list refuses.
	notAllowedReason = "the URL is not allowed by the runner's settings"
)

// urlNetwork is how the URL check reaches the network. Production code leaves
// it at its zero value; only tests in this package set the fields.
type urlNetwork struct {
	// lookup resolves a host name; nil means the system resolver.
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// allowLoopback lets the check call loopback addresses, so a test can reach
	// an httptest server. There is no way to set it from configuration.
	allowLoopback bool
	// deny and allow are the operator's limits (Deps.VerifyURLDeny and VerifyURLAllow).
	deny, allow hostrules.Rules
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
		network := l.x.d.urlNet
		if !l.x.d.VerifyURLDeny.Empty() {
			network.deny = l.x.d.VerifyURLDeny
		}
		if !l.x.d.VerifyURLAllow.Empty() {
			network.allow = l.x.d.VerifyURLAllow
		}
		l.probe = &urlProbe{url: plan.URL, expectStatus: status, expectText: plan.ExpectText, net: network}
	}
	// A step with health checks the service's health address and nothing in ECS,
	// whether the service has ECS fields or not.
	if l.probe != nil && plan.Health {
		l.urlOnly = true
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

// forbiddenError and policyError are the refusals of the shared network rules.
type (
	forbiddenError = safenet.ForbiddenError
	policyError    = safenet.PolicyError
)

// forbiddenAddress says why verify may not call addr, or "" when it may.
func forbiddenAddress(addr netip.Addr, allowLoopback bool) string {
	return safenet.ForbiddenAddress(addr, allowLoopback)
}

// shared is the network rules of the shared safenet package.
func (n urlNetwork) shared() safenet.Network {
	return safenet.Network{Lookup: n.lookup, AllowLoopback: n.allowLoopback, Deny: n.deny, Allow: n.allow}
}

// dialContext resolves the host, refuses the connection when any address it
// resolves to is forbidden, and connects to the checked addresses themselves.
func (n urlNetwork) dialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return n.shared().DialContext(ctx, network, address)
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
		var limited *policyError
		switch {
		case errors.As(err, &refused):
			return urlVerdict{fatal: true, reason: refusedReason, detail: target + " resolves to " + refused.Why}
		case errors.As(err, &limited):
			return urlVerdict{fatal: true, reason: notAllowedReason, detail: target}
		}
		return urlVerdict{reason: couldNotReach(target, err)}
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
		return urlVerdict{reason: "could not read the answer of " + target}
	}
	if !bytes.Contains(body, []byte(p.expectText)) {
		return urlVerdict{reason: fmt.Sprintf("%s answered %d but its first 1 MiB does not contain the expected text", target, resp.StatusCode)}
	}
	return urlVerdict{healthy: true, note: fmt.Sprintf("%s answered %d, text found", target, resp.StatusCode)}
}

// couldNotReach words a failed request. A refused connection, a timeout, a
// reset and every other failure to connect read the same, so the text does not
// tell a closed port from a filtered one (or a live host from a dead one) to
// whoever wrote the URL; only a name that does not exist and a TLS failure, which
// the author can act on, are told apart.
func couldNotReach(target string, err error) string {
	if class := networkClass(err); class != "" {
		return "could not reach " + target + ": " + class
	}
	return "could not reach " + target
}

// networkClass names the failures that may be told apart ("" means: do not say
// more), without addresses or anything the remote side wrote.
func networkClass(err error) string {
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns):
		return "no such host"
	case strings.Contains(err.Error(), "tls:") || strings.Contains(err.Error(), "x509:"):
		return "TLS error"
	case strings.Contains(err.Error(), "redirects"):
		return "too many redirects"
	}
	return ""
}
