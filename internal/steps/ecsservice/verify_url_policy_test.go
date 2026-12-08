package ecsservice

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/hostrules"
)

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
