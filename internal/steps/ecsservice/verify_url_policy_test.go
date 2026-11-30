package ecsservice

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/hostrules"
)

func TestTheCloudMetadataIPv6RangeAndEmbeddedIPv4FormsAreRefused(t *testing.T) {
	refused := []string{
		"fd00:ec2::254", "fd00:ec2::1", "fd00:ec2:0:1::5", // the EC2 IPv6 metadata range fd00:ec2::/32
		"::127.0.0.1", "::169.254.169.254", "::0.0.0.5", // IPv4-compatible
		"::ffff:0:127.0.0.1", "::ffff:0:169.254.169.254", // IPv4-translated (SIIT)
	}
	allowed := []string{
		"fd00::1", "fd00:ec3::1", "fd12:3456::1", "fd00:ec1:ffff::1", // other unique-local addresses
		"::10.1.2.3", "::ffff:0:10.1.2.3", // embedded private IPv4 stays allowed
	}
	for _, a := range refused {
		if forbiddenAddress(netip.MustParseAddr(a), false) == "" {
			t.Errorf("%s is allowed, want it refused", a)
		}
	}
	for _, a := range allowed {
		if why := forbiddenAddress(netip.MustParseAddr(a), false); why != "" {
			t.Errorf("%s is refused (%s), want it allowed", a, why)
		}
	}
	if forbiddenAddress(netip.MustParseAddr("::1"), false) == "" || forbiddenAddress(netip.MustParseAddr("::"), false) == "" {
		t.Error("::1 and :: must stay refused")
	}
}

func mustRules(t *testing.T, entries ...string) hostrules.Rules {
	t.Helper()
	rules, err := hostrules.Parse(entries)
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

const notAllowedByRunner = "the URL is not allowed by the runner's settings"

func TestVerifyOperatorDenyRefusesAtOnceByHostOrByConnectedAddress(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	cases := []struct {
		name string
		deny hostrules.Rules
	}{
		{"host name", mustRules(t, "site.test")},
		{"suffix pattern", mustRules(t, "*.test")},
		{"CIDR of the connected address", mustRules(t, "127.0.0.0/8")},
		{"single address", mustRules(t, "127.0.0.1")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := s.hits.Load()
			f := newFixture(t)
			f.urlOnly(s.urlOf("site.test", "/"), names("site.test"))
			f.urlNet.deny = tc.deny
			out := f.run("verify")
			f.want(out, "failed")
			if !strings.Contains(out.FailureShort, notAllowedByRunner) {
				t.Errorf("failure = %q", out.FailureShort)
			}
			if f.clock.Now() != t0 || s.hits.Load() != before {
				t.Error("the URL was called or waited for although it is denied")
			}
		})
	}
}

func TestVerifyOperatorAllowLimitsToMatchingHostsAndAddresses(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	cases := []struct {
		name  string
		allow hostrules.Rules
		host  string
		ok    bool
	}{
		{"host listed", mustRules(t, "site.test"), "site.test", true},
		{"suffix listed", mustRules(t, "*.test"), "site.test", true},
		{"another host", mustRules(t, "other.test"), "site.test", false},
		{"address range holds the connected address", mustRules(t, "127.0.0.0/8"), "site.test", true},
		{"address range does not", mustRules(t, "10.0.0.0/8"), "site.test", false},
		{"either a host or a range is enough", mustRules(t, "10.0.0.0/8", "site.test"), "site.test", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := s.hits.Load()
			f := newFixture(t)
			f.urlOnly(s.urlOf(tc.host, "/"), names(tc.host))
			f.urlNet.allow = tc.allow
			out := f.run("verify")
			if tc.ok {
				f.want(out, "succeeded")
				return
			}
			f.want(out, "failed")
			if !strings.Contains(out.FailureShort, notAllowedByRunner) || s.hits.Load() != before {
				t.Errorf("failure = %q, hits %d", out.FailureShort, s.hits.Load()-before)
			}
		})
	}
}

func TestVerifyDenyWinsOverAllow(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	f := newFixture(t)
	f.urlOnly(s.urlOf("site.test", "/"), names("site.test"))
	f.urlNet.allow = mustRules(t, "site.test", "127.0.0.0/8")
	f.urlNet.deny = mustRules(t, "127.0.0.1")
	out := f.run("verify")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, notAllowedByRunner) {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestVerifyTakesTheOperatorRulesFromTheDeps(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	f := newFixture(t)
	f.urlOnly(s.urlOf("site.test", "/"), names("site.test"))
	f.verifyDeny = mustRules(t, "site.test")
	out := f.run("verify")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, notAllowedByRunner) {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestNetworkFailuresDoNotTellAClosedPortFromAFilteredOne(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	reset := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	unreachable := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.EHOSTUNREACH)}
	timedOut := &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
	same := []error{refused, reset, unreachable, timedOut, context.DeadlineExceeded, errors.New("something else"), fmt.Errorf("Get: %w", refused)}
	for _, err := range same {
		if got := networkClass(err); got != "" {
			t.Errorf("networkClass(%v) = %q, want nothing that tells the failures apart", err, got)
		}
	}
	if got := networkClass(&net.DNSError{Err: "no such host", Name: "x.test", IsNotFound: true}); got != "no such host" {
		t.Errorf("a missing name reads %q", got)
	}
	if got := networkClass(&tls.CertificateVerificationError{Err: errors.New("x509: certificate signed by unknown authority")}); got != "TLS error" {
		t.Errorf("a TLS failure reads %q", got)
	}

	// A closed port reads exactly "could not reach <url>".
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {})
	port := s.port
	s.srv.Close()
	probe := &urlProbe{url: "http://site.test:" + port + "/", expectStatus: 200, net: urlNetwork{lookup: names("site.test").lookup, allowLoopback: true}}
	verdict := probe.check(context.Background())
	if verdict.healthy || verdict.fatal || verdict.reason != "could not reach http://site.test:"+port+"/" {
		t.Errorf("verdict = %+v", verdict)
	}
}

func TestTheHTTPClientHasNoProxyEvenWhenTheEnvironmentNamesOne(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.invalid:3128")
	t.Setenv("HTTPS_PROXY", "http://proxy.invalid:3128")
	t.Setenv("ALL_PROXY", "http://proxy.invalid:3128")
	first, _ := url.Parse("http://site.test/")
	client := (urlNetwork{}).client(first)
	transport, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport is %T", client.Transport)
	}
	if transport.Proxy != nil {
		t.Error("the transport has a proxy function: the environment could route around the dialer check")
	}
	if transport.DialContext == nil {
		t.Error("the transport has no dialer hook")
	}
}
