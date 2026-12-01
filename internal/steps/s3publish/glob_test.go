package s3publish

import "testing"

func TestGlobMatching(t *testing.T) {
	cases := []struct {
		pattern, rel string
		want         bool
	}{
		{"*.html", "index.html", true},
		{"*.html", "docs/page.html", true}, // no "/" in the pattern: the file name, at any depth
		{"*.html", "index.htm", false},
		{"docs/*.html", "docs/page.html", true},
		{"docs/*.html", "docs/a/page.html", false}, // "*" never crosses "/"
		{"docs/**/*.html", "docs/page.html", true},
		{"docs/**/*.html", "docs/a/b/page.html", true},
		{"**/*", "img/logo.png", true},
		{"**/*", "top.txt", true},
		{"assets/**", "assets/a/b.js", true},
		{"assets/**", "other/a.js", false},
		{"img/?.png", "img/a.png", true},
		{"img/?.png", "img/ab.png", false},
		{"[ab].js", "b.js", true},
	}
	for _, tc := range cases {
		if got := match(tc.pattern, tc.rel); got != tc.want {
			t.Errorf("match(%q, %q) = %v, want %v", tc.pattern, tc.rel, got, tc.want)
		}
	}
}
