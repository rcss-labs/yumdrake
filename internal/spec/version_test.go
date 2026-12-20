package spec

import (
	"strings"
	"testing"
)

func TestCheckVersionSlash(t *testing.T) {
	github := VersionRule{Pattern: ".+", From: "github://o/r"}
	for _, good := range []string{"danny/node-26-nit", "a/b/c"} {
		if err := github.CheckVersion("svc", good); err != nil {
			t.Errorf("github source, version %q refused: %v", good, err)
		}
	}
	for _, bad := range []string{"/a", "a/", "a//b", "a/../b", "a/.b", `a\b`, "a/b.lock", "a/b\n"} {
		if err := github.CheckVersion("svc", bad); err == nil {
			t.Errorf("github source, version %q accepted", bad)
		}
	}
	for name, rule := range map[string]VersionRule{
		"no source": {Pattern: ".+"},
		"s3 source": {Pattern: ".+", From: "s3://bucket/{version}/app.zip"},
	} {
		err := rule.CheckVersion("svc", "a/b")
		want := `service "svc": version "a/b" holds "/", which only a service whose versions come from a GitHub repository (versions.from: github://…) can run`
		if err == nil || err.Error() != want {
			t.Errorf("%s: error = %v, want %q", name, err, want)
		}
	}
}

func TestCheckVersionMessages(t *testing.T) {
	github := VersionRule{Pattern: `^v\d+$`, From: "github://o/r"}
	if err := github.CheckVersion("svc", "main"); err == nil || !strings.Contains(err.Error(), "must match ^v\\d+$") {
		t.Errorf("a pattern miss should say it must match the pattern, got %v", err)
	}
	if err := github.CheckVersion("svc", "a/b"); err == nil || !strings.Contains(err.Error(), "must match") {
		t.Errorf("a branch that misses the pattern should say it must match, got %v", err)
	}
	for _, bad := range []string{"..", ".", `a\b`, "a\nb", "/a", "a/.b"} {
		err := VersionRule{Pattern: ".+", From: "github://o/r"}.CheckVersion("svc", bad)
		if err == nil || strings.Contains(err.Error(), "must match") {
			t.Errorf("version %q: error = %v, want a refusal that does not say \"must match\"", bad, err)
		}
	}
	if err := (VersionRule{Pattern: ".+"}).CheckVersion("svc", "a/b"); err == nil || strings.Contains(err.Error(), "must match") {
		t.Errorf("slash without GitHub source: %v", err)
	}
}

func TestCheckVersionWithoutSlashKeepsItsVerdicts(t *testing.T) {
	rule := VersionRule{}
	for _, good := range []string{"1.0.0", "v1.2.3", "2.0.0-rc.1"} {
		if err := rule.CheckVersion("svc", good); err != nil {
			t.Errorf("%q refused: %v", good, err)
		}
	}
	for _, bad := range []string{"..", ".", `1.0.0\x`, "1.0.0\n", "1.0", "latest", "1.0.0 "} {
		if err := rule.CheckVersion("svc", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
