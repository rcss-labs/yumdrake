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
// is never "." or "..", never holds a "/", a "\" or a control character, since
// a version becomes part of S3 keys and branch names. The error is the text
// shown to the person who chose the version.
func (r VersionRule) CheckVersion(service, version string) error {
	pattern := r.Pattern
	if pattern == "" {
		pattern = DefaultVersionPattern
	}
	invalid := fmt.Errorf("service %q: version %q is not a valid version (it must match %s)", service, version, pattern)
	if version == "." || version == ".." || strings.ContainsAny(version, `/\`) || strings.IndexFunc(version, unicode.IsControl) >= 0 {
		return invalid
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil || !compiled.MatchString(version) {
		return invalid
	}
	return nil
}
