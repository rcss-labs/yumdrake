package httprequest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
)

const proxyChildFlag = "YUMDRAKE_TEST_PROXY_CHILD"

// The environment's proxy is never used: with every proxy variable set, the
// target gets the request and the proxy sees nothing. (The target is a name, as
// the standard library never proxies localhost and literal loopback addresses.)
//
// The standard library reads the proxy variables once per process, so earlier
// tests would fix them empty: the check runs in a fresh process of the test binary.
func TestNoProxyFromTheEnvironmentIsUsed(t *testing.T) {
	if os.Getenv(proxyChildFlag) == "" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestNoProxyFromTheEnvironmentIsUsed$", "-test.count=1") //nolint:gosec // re-executes this test binary
		cmd.Env = append(os.Environ(), proxyChildFlag+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("the check in a fresh process failed: %v\n%s", err, output)
		}
		return
	}
	var proxied atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied.Add(1)
		w.WriteHeader(502)
	}))
	t.Cleanup(proxy.Close)
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(name, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	s := newServer(t, false, answering(200, "direct"))
	_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
	f := newFixture(t, "http://app.test:"+port+"/api")
	f.network.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	f.want(f.run(), "succeeded")
	if s.hits.Load() != 1 || proxied.Load() != 0 {
		t.Errorf("target saw %d requests, proxy saw %d: the environment's proxy must never be used", s.hits.Load(), proxied.Load())
	}
}

func TestATLSServerThatOnlyOffersTLS11IsRefusedBeforeAnythingIsWritten(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11} //nolint:gosec // an old server on purpose
	srv.StartTLS()
	t.Cleanup(srv.Close)
	f := newFixture(t, srv.URL+"/api")
	f.roots = x509.NewCertPool()
	f.roots.AddCert(srv.Certificate())
	out := f.run()
	f.want(out, "failed")
	if hits.Load() != 0 || !strings.HasSuffix(out.FailureShort, ": TLS error") || opState(f) != "failed" {
		t.Errorf("short = %q, hits = %d, op = %s", out.FailureShort, hits.Load(), opState(f))
	}
}

func TestHTTP2IsNotUsedEvenWhenTheServerOffersIt(t *testing.T) {
	var proto atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto.Store(int64(r.ProtoMajor))
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	f := newFixture(t, srv.URL+"/api")
	f.roots = x509.NewCertPool()
	f.roots.AddCert(srv.Certificate())
	f.want(f.run(), "succeeded")
	if proto.Load() != 1 {
		t.Errorf("the server saw HTTP/%d, want HTTP/1.1: a multiplexed connection could replay the request", proto.Load())
	}
}

func TestTheAnswerIsReadOnlyUpToOneMiBAndJudgedOnThatPart(t *testing.T) {
	var written atomic.Int64
	s := newServer(t, false, func(w http.ResponseWriter, _ *http.Request) {
		chunk := []byte(strings.Repeat("a", 64<<10))
		copy(chunk, "needle")
		for range 1024 { // 64 MiB on offer
			n, err := w.Write(chunk)
			written.Add(int64(n))
			if err != nil {
				return
			}
		}
	})
	f := newFixture(t, s.URL)
	f.plan.ExpectText = "needle" // in the first MiB
	out := f.run()
	f.want(out, "succeeded")
	if got := written.Load(); got > 32<<20 {
		t.Errorf("the server wrote %d bytes: the runner must stop reading at 1 MiB", got)
	}
	if res := string(f.env.OpsSnapshot()[0].Result); !strings.Contains(res, `"searched_part":true`) {
		t.Errorf("record = %.200s: an answer longer than 1 MiB must be marked as searched in part", res)
	}
}

// When the connection fails before the write at the very moment the leg's
// context ends, Do leaves the operation intended and the next attempt says
// unknown: so does this one.
func TestAConnectFailureWhileTheLegIsStoppedIsUnknownLikeTheNextAttemptWillBe(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := newFixture(t, "http://nosuch.test:8080/api")
	f.ctx = ctx
	f.network.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		cancel()
		return nil, &net.DNSError{Err: "no such host", Name: "nosuch.test", IsNotFound: true}
	}
	out := f.run()
	f.want(out, "unknown")
	if want := "the leg was stopped while connecting to http://nosuch.test:8080/api: the request was most likely not sent, but it is not recorded as failed, so it was not sent again"; out.FailureShort != want {
		t.Errorf("short = %q, want %q", out.FailureShort, want)
	}
	if opState(f) != "intended" {
		t.Errorf("the operation is %q", opState(f))
	}
}
