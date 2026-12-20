package spec

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// DefaultVersionPattern is the pattern of a service that sets no versions.pattern.
const DefaultVersionPattern = defaultVersionPattern

// CheckVersion says whether version may be run for a service with this rule:
// it must match the rule's pattern (the default one when none is set), and it
// is never "." or "..", a "\" or a control character, since a version becomes
// part of S3 keys and branch names. A "/" is allowed only in a branch of a
// GitHub repository (versions.from: github://…) that is a valid ref name and
// has no path segment starting with ".". The error is the text shown to the
// person who chose the version.
func (r VersionRule) CheckVersion(service, version string) error {
	pattern := r.Pattern
	if pattern == "" {
		pattern = DefaultVersionPattern
	}
	if version == "." || version == ".." || strings.Contains(version, `\`) || strings.IndexFunc(version, unicode.IsControl) >= 0 {
		return fmt.Errorf("service %q: version %q is not a valid version (it holds a character a version cannot have)", service, version)
	}
	if strings.Contains(version, "/") {
		if _, github := r.GitHubRepo(); !github {
			return fmt.Errorf("service %q: version %q holds \"/\", which only a service whose versions come from a GitHub repository (versions.from: github://…) can run", service, version)
		}
		if RefProblem(version) != "" {
			return fmt.Errorf("service %q: version %q is not a valid branch name", service, version)
		}
		for _, segment := range strings.Split(version, "/") {
			if strings.HasPrefix(segment, ".") {
				return fmt.Errorf("service %q: version %q is not a valid version (a part between slashes cannot start with \".\")", service, version)
			}
		}
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil || !compiled.MatchString(version) {
		return fmt.Errorf("service %q: version %q is not a valid version (it must match %s)", service, version, pattern)
	}
	return nil
}
