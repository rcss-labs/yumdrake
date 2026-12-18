package terraducktel

import (
	"strings"
	"testing"
)

func TestValidateURL(t *testing.T) {
	good := []string{
		"https://tdt.example.com",
		"https://tdt.example.com/",
		"https://10.0.0.5:8443/tdt",
		"http://localhost:8000",
		"http://LOCALHOST",
		"http://127.0.0.1:8000",
		"http://127.5.6.7",
		"http://[::1]:8000",
	}
	for _, raw := range good {
		if err := ValidateURL(raw); err != nil {
			t.Errorf("ValidateURL(%q) = %v, want nil", raw, err)
		}
	}
	bad := []string{
		"",
		"tdt.example.com",
		"ftp://tdt.example.com",
		"http://tdt.example.com",
		"http://10.0.0.5",
		"http://[::2]",
		"https://",
		"https://user:hunter2@tdt.example.com",
		"https://user@tdt.example.com",
		"https://tdt.example.com?x=1",
		"https://tdt.example.com/a#frag",
		"https://tdt.example.com#",
		"https://tdt.example.com/%zz",
	}
	for _, raw := range bad {
		err := ValidateURL(raw)
		if err == nil {
			t.Errorf("ValidateURL(%q) = nil, want error", raw)
			continue
		}
		if strings.Contains(err.Error(), "hunter2") {
			t.Errorf("ValidateURL(%q) error echoes userinfo: %v", raw, err)
		}
	}
}

func TestNormalizeURLTrimsTrailingSlash(t *testing.T) {
	got, err := normalizeURL("https://tdt.example.com/sub/")
	if err != nil || got != "https://tdt.example.com/sub" {
		t.Fatalf("normalizeURL = %q, %v", got, err)
	}
}
