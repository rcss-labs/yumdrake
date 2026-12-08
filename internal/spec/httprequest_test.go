package spec

import (
	"testing"
	"time"
)

func TestShownURLDropsQueryAndFragment(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"https://status.example.com/hook?token=abc#frag", "https://status.example.com/hook"},
		{"https://status.example.com/hook", "https://status.example.com/hook"},
		{"https://status.example.com:8443/a/b?x=1", "https://status.example.com:8443/a/b"},
		{"https://user:pass@status.example.com/hook?x=1", "https://status.example.com/hook"},
		{"http://[::1", "the address"},
		{"", "the address"},
		{"/no/host", "the address"},
	} {
		if got := ShownURL(tc.raw); got != tc.want {
			t.Errorf("ShownURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestEffectiveHTTPRequestTimeoutDefaultsAndCaps(t *testing.T) {
	for _, tc := range []struct{ set, want time.Duration }{
		{0, DefaultHTTPRequestTimeout},
		{10 * time.Second, 10 * time.Second},
		{MaxHTTPRequestTimeout, MaxHTTPRequestTimeout},
		{time.Hour, MaxHTTPRequestTimeout},
	} {
		if got := (Step{Timeout: tc.set}).EffectiveHTTPRequestTimeout(); got != tc.want {
			t.Errorf("timeout %v gave %v, want %v", tc.set, got, tc.want)
		}
	}
}
