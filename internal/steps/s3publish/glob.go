package s3publish

import (
	"path"
	"strings"
)

// match says whether the file at rel (a /-separated path relative to the
// published folder) matches pattern. The rules, which the docs repeat:
//
//   - A pattern with no "/" is matched against the file's name at any depth,
//     so "*.html" and "*.js" mean every such file of the site.
//   - A pattern with "/" is matched against the whole relative path, segment
//     by segment; "*", "?" and "[..]" never cross a "/".
//   - A whole segment "**" matches any number of folders, none included:
//     "assets/**/*.js" matches assets/a.js and assets/x/y/a.js.
//
// The syntax of each segment is that of path.Match, which is what the job
// parser checks, so every pattern the parser accepts has a meaning here.
func match(pattern, rel string) bool {
	if !strings.Contains(pattern, "/") {
		ok, err := path.Match(pattern, path.Base(rel))
		return err == nil && ok
	}
	return matchSegments(strings.Split(pattern, "/"), strings.Split(rel, "/"))
}

func matchSegments(pattern, name []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			rest := pattern[1:]
			if len(rest) == 0 {
				return true
			}
			for skip := 0; skip <= len(name); skip++ {
				if matchSegments(rest, name[skip:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		ok, err := path.Match(pattern[0], name[0])
		if err != nil || !ok {
			return false
		}
		pattern, name = pattern[1:], name[1:]
	}
	return len(name) == 0
}
