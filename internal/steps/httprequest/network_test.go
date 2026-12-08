package httprequest

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/hostrules"
)

// The words of the plan's address check, repeated here so that a change to them is noticed.
const (
	wantRefusedAddress = "the URL resolves to an address http-request may not call"
	wantRefusedPrivate = "the URL resolves to a private address; the operator can allow it with YUMDRAKE_HTTP_REQUEST_ALLOW"
)

// names resolves host names to the given addresses.
func names(answers map[string]string) func(context.Context, string) ([]netip.Addr, error) {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		if addr, ok := answers[host]; ok {
			return []netip.Addr{netip.MustParseAddr(addr)}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
}

func TestAnAddressTheRunnerMayNotCallIsRefusedAtSendAndNothingIsSent(t *testing.T) {
	s := newServer(t, false, answering(200, "reached"))
	_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
	for name, tc := range map[string]struct {
		url    string
		lookup map[string]string
		short  string
	}{
		"literal loopback":            {url: "http://127.0.0.1:" + port + "/", short: wantRefusedAddress},
		"localhost":                   {url: "http://localhost:" + port + "/", short: wantRefusedAddress},
		"IPv4-mapped loopback":        {url: "http://[::ffff:127.0.0.1]:" + port + "/", short: wantRefusedAddress},
		"IPv4-mapped in hex":          {url: "http://[::ffff:7f00:1]:" + port + "/", short: wantRefusedAddress},
		"IPv6 loopback":               {url: "http://[::1]:" + port + "/", short: wantRefusedAddress},
		"name that resolves to it":    {url: "http://app.test:" + port + "/", lookup: map[string]string{"app.test": "127.0.0.1"}, short: wantRefusedAddress},
		"metadata address":            {url: "http://169.254.169.254/latest", short: wantRefusedAddress},
		"link-local":                  {url: "http://169.254.1.1/", short: wantRefusedAddress},
		"IPv6 metadata range":         {url: "http://[fd00:ec2::254]/", short: wantRefusedAddress},
		"unspecified":                 {url: "http://0.0.0.0:" + port + "/", short: wantRefusedAddress},
		"private literal":             {url: "http://10.1.2.3/", short: wantRefusedPrivate},
		"private name":                {url: "http://intranet.test/", lookup: map[string]string{"intranet.test": "192.168.1.5"}, short: wantRefusedPrivate},
		"IPv4-mapped private literal": {url: "http://[::ffff:10.1.2.3]/", short: wantRefusedPrivate},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, tc.url)
			f.network.AllowLoopback = false
			if tc.lookup != nil {
				f.network.Lookup = names(tc.lookup)
			}
			out := f.run()
			f.want(out, "failed")
			if out.FailureShort != tc.short {
				t.Errorf("short = %q, want %q", out.FailureShort, tc.short)
			}
			if opState(f) != "failed" {
				t.Errorf("the operation is %q, want failed", opState(f))
			}
		})
	}
	if s.hits.Load() != 0 {
		t.Errorf("the server saw %d requests: a refused address must not be reached", s.hits.Load())
	}
}

func TestAPrivateAddressTheOperatorAllowsIsTriedButLoopbackNeverIs(t *testing.T) {
	allow, err := hostrules.Parse([]string{"intranet.test"})
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, "http://intranet.test/api")
	f.network.AllowLoopback = false
	f.network.Lookup = names(map[string]string{"intranet.test": "10.255.255.1"})
	f.network.PrivateAllow = allow
	f.timeout = 300 * time.Millisecond
	out := f.run()
	if strings.Contains(out.FailureShort, "may not call") || strings.Contains(out.FailureShort, "private address") {
		t.Errorf("an allowed private host was refused: %q", out.FailureShort)
	}

	// The operator's allowance never lets in what is never allowed.
	s := newServer(t, false, answering(200, "reached"))
	_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
	allowAll, _ := hostrules.Parse([]string{"intranet.test", "127.0.0.0/8"})
	f = newFixture(t, "http://intranet.test:"+port+"/")
	f.network.AllowLoopback = false
	f.network.Lookup = names(map[string]string{"intranet.test": "127.0.0.1"})
	f.network.PrivateAllow = allowAll
	out = f.run()
	f.want(out, "failed")
	if out.FailureShort != wantRefusedAddress || s.hits.Load() != 0 {
		t.Errorf("short = %q, hits = %d", out.FailureShort, s.hits.Load())
	}
}

func TestAnAddressIsCheckedAtSendWhateverThePlanSawBefore(t *testing.T) {
	s := newServer(t, false, answering(200, "reached"))
	_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
	f := newFixture(t, "http://app.test:"+port+"/")
	f.network.AllowLoopback = false
	answers := map[string]string{"app.test": "93.184.216.34"} // what the plan saw
	f.network.Lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return names(answers)(ctx, host)
	}
	answers["app.test"] = "127.0.0.1" // what the name resolves to when the request goes out
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != wantRefusedAddress || s.hits.Load() != 0 {
		t.Errorf("short = %q, hits = %d", out.FailureShort, s.hits.Load())
	}
}
