package ecsservice

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// site is a test HTTP server and the names that resolve to it.
type site struct {
	srv  *httptest.Server
	port string
	hits atomic.Int64
}

func newSite(t *testing.T, handler http.HandlerFunc) *site {
	t.Helper()
	s := &site{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(s.srv.Close)
	_, s.port, _ = net.SplitHostPort(s.srv.Listener.Addr().String())
	return s
}

// urlOf is a URL of the site under one of the test host names.
func (s *site) urlOf(host, path string) string { return "http://" + host + ":" + s.port + path }

// loopbackNames resolves the given names to 127.0.0.1 and counts the lookups.
type loopbackNames struct {
	mu      sync.Mutex
	lookups map[string]int
	answer  map[string][]netip.Addr
}

func (n *loopbackNames) lookup(_ context.Context, host string) ([]netip.Addr, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.lookups == nil {
		n.lookups = map[string]int{}
	}
	n.lookups[host]++
	if addrs, ok := n.answer[host]; ok {
		return addrs, nil
	}
	return nil, fmt.Errorf("no such host %s", host)
}

func names(hosts ...string) *loopbackNames {
	n := &loopbackNames{answer: map[string][]netip.Addr{}}
	for _, h := range hosts {
		n.answer[h] = []netip.Addr{netip.MustParseAddr("127.0.0.1")}
	}
	return n
}

func (f *fixture) urlOnly(url string, n *loopbackNames) {
	f.noECS = true
	f.step.URL = url
	f.urlNet = urlNetwork{lookup: n.lookup, allowLoopback: true}
}

func TestVerifyAURLOnlyServiceIsHealthyAfterAnsweringForTheWholeWindowWithoutAWS(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	f := newFixture(t)
	f.urlOnly(s.urlOf("site.test", "/health"), names("site.test"))
	f.step.StableFor = time.Minute
	out := f.run("verify")
	f.want(out, "succeeded")
	if f.awsAsked != 0 || len(f.aws.calls) != 0 {
		t.Errorf("a service without ECS fields asked AWS: %d credential requests, %v", f.awsAsked, f.aws.calls)
	}
	if elapsed := f.clock.Now().Sub(t0); elapsed < time.Minute {
		t.Errorf("succeeded after %v, before the 1m window", elapsed)
	}
	if keys := f.env.DoKeys(); len(keys) != 0 {
		t.Errorf("verify only reads, but called Do with %v", keys)
	}
	if !strings.Contains(f.log(), "answered 200") {
		t.Errorf("the log does not say what the URL answered:\n%s", f.log())
	}
}

func TestVerifyAWrongStatusIsNotHealthyYetAndFailsAtTheTimeoutNeverUnknown(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	f := newFixture(t)
	f.urlOnly(s.urlOf("site.test", "/"), names("site.test"))
	f.timeout = time.Minute
	out := f.run("verify")
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "answered 503, expected 200") && !strings.Contains(out.FailureShort, "answered 503, expected 200") {
		t.Errorf("failure = %q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestVerifyExpectStatusOtherThan200(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	f := newFixture(t)
	f.urlOnly(s.urlOf("site.test", "/"), names("site.test"))
	f.step.ExpectStatus = 204
	f.want(f.run("verify"), "succeeded")
}

func TestVerifyABlipOfTheURLRestartsTheWindow(t *testing.T) {
	var requests atomic.Int64
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 4 { // 15s into the window
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	f := newFixture(t)
	f.urlOnly(s.urlOf("site.test", "/"), names("site.test"))
	f.step.StableFor = 30 * time.Second
	f.want(f.run("verify"), "succeeded")
	if elapsed := f.clock.Now().Sub(t0); elapsed < 50*time.Second {
		t.Errorf("finished after %v: the blip did not restart the 30s window", elapsed)
	}
}

func TestVerifyExpectTextMustBeInTheFirstMebibyteOfTheBody(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/yes":
			_, _ = w.Write([]byte("<html>SECRET-BODY-MARKER version 1.2.3</html>"))
		case "/late":
			_, _ = w.Write([]byte(strings.Repeat("a", 1<<20)))
			_, _ = w.Write([]byte("needle"))
		default:
			_, _ = w.Write([]byte("nothing here"))
		}
	})
	n := names("site.test")

	f := newFixture(t)
	f.urlOnly(s.urlOf("site.test", "/yes"), n)
	f.step.ExpectText = "version 1.2.3"
	f.want(f.run("verify"), "succeeded")
	if strings.Contains(f.log(), "SECRET-BODY-MARKER") {
		t.Errorf("the response body reached the log:\n%s", f.log())
	}
	if !strings.Contains(f.log(), "text found") {
		t.Errorf("the log does not say the text was found:\n%s", f.log())
	}

	for _, path := range []string{"/no", "/late"} {
		g := newFixture(t)
		g.urlOnly(s.urlOf("site.test", path), n)
		g.step.ExpectText = "needle"
		g.timeout = time.Minute
		out := g.run("verify")
		g.want(out, "failed")
		if !strings.Contains(out.FailureShort+out.FailureDetail, "does not contain the expected text") {
			t.Errorf("%s: failure = %q / %q", path, out.FailureShort, out.FailureDetail)
		}
	}
}

func TestVerifyRedirectsStayOnTheSameHostAndAreLimited(t *testing.T) {
	var other atomic.Int64
	otherSite := newSite(t, func(w http.ResponseWriter, r *http.Request) { other.Add(1); _, _ = w.Write([]byte("elsewhere")) })
	n := names("site.test", "other.test")
	hops := atomic.Int64{}
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/same":
			http.Redirect(w, r, "/final", http.StatusFound)
		case r.URL.Path == "/final":
			_, _ = w.Write([]byte("ok"))
		case r.URL.Path == "/away":
			http.Redirect(w, r, otherSite.urlOf("other.test", "/"), http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/loop"):
			hops.Add(1)
			http.Redirect(w, r, "/loop", http.StatusFound)
		}
	})

	f := newFixture(t)
	f.urlOnly(s.urlOf("site.test", "/same"), n)
	f.want(f.run("verify"), "succeeded")

	g := newFixture(t)
	g.urlOnly(s.urlOf("site.test", "/away"), n)
	g.timeout = 30 * time.Second
	out := g.run("verify")
	g.want(out, "failed")
	if other.Load() != 0 {
		t.Errorf("a redirect to another host was followed (%d requests)", other.Load())
	}
	if !strings.Contains(out.FailureShort+out.FailureDetail, "answered 302") {
		t.Errorf("failure = %q / %q", out.FailureShort, out.FailureDetail)
	}

	h := newFixture(t)
	h.urlOnly(s.urlOf("site.test", "/loop"), n)
	h.timeout = 6 * time.Second
	h.want(h.run("verify"), "failed")
	if n := hops.Load(); n == 0 || n%6 != 0 { // each poll makes the first request and exactly five redirects
		t.Errorf("%d requests in all, want a multiple of 6 (the request and 5 redirects per poll)", n)
	}
}

func TestVerifyRefusesAddressesItMayNotCallAtOnceAndWithoutConnecting(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	cases := []struct {
		name, url string
		resolve   []string // what a host name resolves to; "" means the URL has an address already
	}{
		{"loopback literal", "http://127.0.0.1:" + s.port + "/", nil},
		{"loopback v6 literal", "http://[::1]:" + s.port + "/", nil},
		{"metadata literal", "http://169.254.169.254/latest/meta-data/", nil},
		{"link-local v6 literal", "http://[fe80::1]/", nil},
		{"unspecified literal", "http://0.0.0.0:" + s.port + "/", nil},
		{"multicast literal", "http://224.0.0.1/", nil},
		{"mapped loopback", "http://[::ffff:127.0.0.1]:" + s.port + "/", nil},
		{"name that resolves to loopback", "http://rebind.test:" + s.port + "/", []string{"127.0.0.1"}},
		{"name that resolves to the metadata address", "http://rebind.test/", []string{"169.254.169.254"}},
		{"name that resolves to link-local v6", "http://rebind.test/", []string{"fe80::1"}},
		{"name with one good and one bad address", "http://rebind.test:" + s.port + "/", []string{"203.0.113.9", "127.0.0.1"}},
		{"name that resolves to nat64 loopback", "http://rebind.test/", []string{"64:ff9b::7f00:1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := s.hits.Load()
			n := &loopbackNames{answer: map[string][]netip.Addr{}}
			for _, a := range tc.resolve {
				n.answer["rebind.test"] = append(n.answer["rebind.test"], netip.MustParseAddr(a))
			}
			f := newFixture(t)
			f.noECS = true
			f.step.URL = tc.url
			f.urlNet = urlNetwork{lookup: n.lookup} // production rules: loopback is not allowed
			out := f.run("verify")
			f.want(out, "failed")
			if !strings.Contains(out.FailureShort, "the URL resolves to an address verify may not call") {
				t.Errorf("failure = %q", out.FailureShort)
			}
			if f.clock.Now() != t0 {
				t.Errorf("it waited %v for an address that can never be called", f.clock.Now().Sub(t0))
			}
			if s.hits.Load() != before {
				t.Error("the server was reached")
			}
		})
	}
}

func TestVerifyAllowsPrivateRangesButNotTheOnesItRefuses(t *testing.T) {
	allowed := []string{
		"10.1.2.3", "172.16.0.9", "172.31.255.1", "192.168.1.1", "fd12:3456::1", "203.0.113.5", "8.8.8.8", "2001:db8::1",
		"fd00::1", "fd00:ec3::1", "fd00:ec1:ffff::1", // other unique-local addresses
		"::10.1.2.3", "::ffff:0:10.1.2.3", // embedded private IPv4 stays allowed
	}
	refused := []string{
		"127.0.0.1", "127.8.9.10", "::1", "169.254.169.254", "169.254.0.1", "fe80::1", "0.0.0.0", "::", "0.1.2.3", "224.0.0.1", "239.255.255.250", "ff02::1", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "64:ff9b::7f00:1",
		"fd00:ec2::254", "fd00:ec2::1", "fd00:ec2:0:1::5", // the EC2 IPv6 metadata range fd00:ec2::/32
		"::127.0.0.1", "::169.254.169.254", "::0.0.0.5", // IPv4-compatible
		"::ffff:0:127.0.0.1", "::ffff:0:169.254.169.254", // IPv4-translated (SIIT)
	}
	for _, a := range allowed {
		if why := forbiddenAddress(netip.MustParseAddr(a), false); why != "" {
			t.Errorf("%s is refused (%s), want it allowed", a, why)
		}
	}
	for _, a := range refused {
		if forbiddenAddress(netip.MustParseAddr(a), false) == "" {
			t.Errorf("%s is allowed, want it refused", a)
		}
	}
	// The test option allows loopback and nothing else.
	if forbiddenAddress(netip.MustParseAddr("127.0.0.1"), true) != "" || forbiddenAddress(netip.MustParseAddr("169.254.169.254"), true) == "" {
		t.Error("allowLoopback must allow loopback only")
	}
}

func TestVerifyResolvesOnceAndCallsTheAddressItChecked(t *testing.T) {
	// The name answers with a safe address the first time and a forbidden one on
	// any later lookup: a client that resolved again to connect would be sent there.
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	var lookups atomic.Int64
	f := newFixture(t)
	f.noECS = true
	f.step.URL = s.urlOf("rebind.test", "/")
	f.urlNet = urlNetwork{allowLoopback: true, lookup: func(context.Context, string) ([]netip.Addr, error) {
		if lookups.Add(1) == 1 {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}}
	f.step.StableFor = 5 * time.Second
	// Each poll resolves again (a new name lookup is allowed to give a new answer,
	// and then the check refuses it); within one request there is exactly one lookup.
	out := f.run("verify")
	if out.State != "failed" || !strings.Contains(out.FailureShort, "may not call") {
		t.Fatalf("a name that later resolves to the metadata address must be refused: %q %q", out.State, out.FailureShort)
	}
	if lookups.Load() != 2 {
		t.Errorf("%d lookups for two polls, want one per poll", lookups.Load())
	}
}

func TestVerifySendsNoCredentialsCookiesOrProxyAndIdentifiesItself(t *testing.T) {
	var mu sync.Mutex
	var seen []http.Header
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "abc"}) //nolint:gosec // a test server
		_, _ = w.Write([]byte("ok"))
	})
	f := newFixture(t)
	f.urlOnly(s.urlOf("site.test", "/"), names("site.test"))
	f.step.StableFor = 15 * time.Second
	f.want(f.run("verify"), "succeeded")
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 2 {
		t.Fatalf("%d requests", len(seen))
	}
	for _, h := range seen {
		if h.Get("User-Agent") != "yumdrake-verify" || h.Get("Authorization") != "" || h.Get("Cookie") != "" {
			t.Errorf("headers = %v", h)
		}
	}
}

func TestVerifyRefusesAURLThatCarriesCredentials(t *testing.T) {
	f := newFixture(t)
	f.noECS = true
	f.step.URL = "http://user:password@site.test/"
	f.urlNet = urlNetwork{lookup: names("site.test").lookup, allowLoopback: true}
	out := f.run("verify")
	f.want(out, "failed")
	if strings.Contains(out.FailureShort+out.FailureDetail+f.log(), "password") {
		t.Error("the password reached the outcome or the log")
	}
}

func TestVerifyAConnectionErrorIsNotHealthyYetUntilTheTimeout(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {})
	port := s.port
	s.srv.Close() // nothing listens there any more
	f := newFixture(t)
	f.urlOnly("http://site.test:"+port+"/", names("site.test"))
	f.timeout = 30 * time.Second
	out := f.run("verify")
	f.want(out, "failed")
	if elapsed := f.clock.Now().Sub(t0); elapsed < 30*time.Second {
		t.Errorf("gave up after %v, before the timeout", elapsed)
	}
}

func TestVerifyAServiceWithECSFieldsAndAURLNeedsBoth(t *testing.T) {
	var healthy atomic.Bool
	healthy.Store(true)
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})
	n := names("site.test")

	// Both fine.
	f := newFixture(t)
	f.step.URL = s.urlOf("site.test", "/")
	f.urlNet = urlNetwork{lookup: n.lookup, allowLoopback: true}
	f.want(f.run("verify"), "succeeded")
	if f.awsAsked == 0 {
		t.Error("the ECS conditions were not checked")
	}

	// The URL is down while ECS is healthy.
	healthy.Store(false)
	g := newFixture(t)
	g.step.URL = s.urlOf("site.test", "/")
	g.urlNet = urlNetwork{lookup: n.lookup, allowLoopback: true}
	g.timeout = 30 * time.Second
	g.want(g.run("verify"), "failed")

	// The URL is fine while the service is short of tasks.
	healthy.Store(true)
	h := newFixture(t)
	h.step.URL = s.urlOf("site.test", "/")
	h.urlNet = urlNetwork{lookup: n.lookup, allowLoopback: true}
	h.aws.svc.RunningCount = 1
	h.timeout = 30 * time.Second
	out := h.run("verify")
	h.want(out, "failed")
}

func TestVerifyWithoutECSFieldsAndWithoutAURLHasNothingToCheck(t *testing.T) {
	f := newFixture(t)
	f.noECS = true
	out := f.run("verify")
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "nothing to check") {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestVerifyCancelledWhileCheckingAURL(t *testing.T) {
	s := newSite(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	f := newFixture(t)
	f.urlOnly(s.urlOf("site.test", "/"), names("site.test"))
	f.env.SetCancel(true)
	f.want(f.run("verify"), "cancelled")
}
