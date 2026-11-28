package api

import (
	"net/http"
	"net/netip"
	"testing"
)

func TestClientIP(t *testing.T) {
	t.Parallel()
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("fd00::/8")}
	cases := []struct {
		name   string
		peer   string
		header []string
		want   string
	}{
		{"untrusted peer with forged header", "203.0.113.9:4444", []string{"198.51.100.1"}, "203.0.113.9"},
		{"trusted peer one hop", "10.0.0.5:1", []string{"198.51.100.7"}, "198.51.100.7"},
		{"two trusted hops", "10.0.0.5:1", []string{"198.51.100.7, 10.1.1.1"}, "198.51.100.7"},
		{"forged left-most entry ignored", "10.0.0.5:1", []string{"1.2.3.4, 198.51.100.7"}, "198.51.100.7"},
		{"entries across header lines", "10.0.0.5:1", []string{"1.2.3.4", "198.51.100.7, 10.1.1.1"}, "198.51.100.7"},
		{"garbage entry ends the walk at the last trusted hop", "10.0.0.5:1", []string{"198.51.100.7, garbage, 10.1.1.1"}, "10.1.1.1"},
		{"garbage entry first returns the peer", "10.0.0.5:1", []string{"198.51.100.7, 10.1.1.1, garbage"}, "10.0.0.5"},
		{"mapped trusted entry is unmapped before the trust check", "10.0.0.5:1", []string{"198.51.100.7, ::ffff:10.1.1.1"}, "198.51.100.7"},
		{"mapped trusted peer is unmapped before the trust check", "[::ffff:10.0.0.5]:1", []string{"198.51.100.7"}, "198.51.100.7"},
		{"garbage after accepted entry", "10.0.0.5:1", []string{"198.51.100.7, 10.1.1.1, garbage"}, "10.0.0.5"},
		{"no header", "10.0.0.5:1", nil, "10.0.0.5"},
		{"all entries trusted", "10.0.0.5:1", []string{"10.2.2.2, 10.3.3.3"}, "10.0.0.5"},
		{"mapped IPv4 peer", "[::ffff:203.0.113.9]:80", nil, "203.0.113.9"},
		{"mapped IPv4 entry", "10.0.0.5:1", []string{"::ffff:198.51.100.7"}, "198.51.100.7"},
		{"IPv6 client", "[fd00::1]:1", []string{"2001:db8::1"}, "2001:db8::1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &http.Request{RemoteAddr: tc.peer, Header: http.Header{}}
			for _, line := range tc.header {
				r.Header.Add("X-Forwarded-For", line)
			}
			if got := clientIP(r, trusted); got.String() != tc.want {
				t.Errorf("clientIP = %v, want %s", got, tc.want)
			}
		})
	}
}

func TestClientKey(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"203.0.113.9":          "203.0.113.9",
		"::ffff:203.0.113.9":   "203.0.113.9",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1": "2001:db8:1:2::/64",
		"2001:db8:1:3::1":      "2001:db8:1:3::/64",
	}
	for in, want := range cases {
		if got := clientKey(netip.MustParseAddr(in)); got != want {
			t.Errorf("clientKey(%s) = %q, want %q", in, got, want)
		}
	}
}
