package mimetype_test

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/mimetype"
)

func TestForFileUsesTheExtensionCaseInsensitively(t *testing.T) {
	cases := map[string]string{
		"index.html":           "text/html; charset=utf-8",
		"assets/app.JS":        "text/javascript; charset=utf-8",
		"a/b/style.css":        "text/css; charset=utf-8",
		"logo.svg":             "image/svg+xml",
		"data.json":            "application/json",
		"font.woff2":           "font/woff2",
		"site.zip":             "application/zip",
		"archive.tar.gz":       "application/gzip",
		"README":               mimetype.Default,
		"weird.unknownsuffix":  mimetype.Default,
		".hidden":              mimetype.Default,
		"releases/1.2.3/site":  mimetype.Default,
		"dir.with.dots/readme": mimetype.Default,
	}
	for name, want := range cases {
		if got := mimetype.ForFile(name); got != want {
			t.Errorf("ForFile(%q) = %q, want %q", name, got, want)
		}
	}
}
