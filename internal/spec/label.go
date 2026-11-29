package spec

import "regexp"

// LabelPattern is the one rule for an environment label, in the spec, the
// database, the API and the web forms.
const LabelPattern = "^[a-z][a-z0-9-]{0,31}$"

// LabelRule says LabelPattern in words, for error messages.
const LabelRule = "lowercase letters, digits and hyphens, starting with a letter, at most 32 characters"

var labelRegexp = regexp.MustCompile(LabelPattern)

// ValidLabel reports whether label follows LabelPattern. The empty string is
// not a label.
func ValidLabel(label string) bool {
	return labelRegexp.MatchString(label)
}
