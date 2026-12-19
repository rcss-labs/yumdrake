package outputs

import (
	"fmt"
	"regexp"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// signedLinkParameter is a parameter of a signed AWS link: a value that holds
// one could be used to reach what it was signed for.
var signedLinkParameter = regexp.MustCompile(`(?i)X-Amz-[A-Za-z0-9-]+=`)

// Settle turns what an action reported into the outputs stored with its
// succeeded leg: exactly the names the table of spec.FixedOutputs gives the
// action for the step's do (one the action did not find is stored empty, one it invented is
// dropped), each value cleaned and cut to the limits of an output.
//
// A value from outside Yumdrake (spec.OutsideOutput: a function's answer) is
// also looked at: when it holds a signed link, or a secret of the run, or when
// the secrets cannot be read to find out, it is not stored at all (no key), so
// a step that reads it fails instead of running with an empty string. The
// secrets are asked for through secrets, only for a non-empty value from
// outside, and at most once; nil means there are none. The values Yumdrake
// knows are never compared with secrets: a short secret would blank them. The
// lines are for the leg's log; they name the output and never repeat a value.
// The secret is looked for in the value as reported, before it is cut, so a cut
// cannot leave a part of one.
func Settle(use, do string, values map[string]string, secrets func() (func(string) bool, error)) (map[string]string, []string) {
	names := spec.FixedOutputs(use, do)
	settled := make(map[string]string, len(names))
	var lines []string
	var holds func(string) bool
	var checkErr error
	checked := false
	check := func() {
		if !checked {
			checked = true
			if secrets != nil {
				holds, checkErr = secrets()
			}
		}
	}
	for _, name := range names {
		raw, given := values[name]
		if !given && spec.GivenOnlyOutput(use, name) {
			continue
		}
		value, cut := spec.CleanOutputValue(raw)
		if spec.OutsideOutput(use, name) && raw != "" {
			if signedLinkParameter.MatchString(raw) {
				lines = append(lines, fmt.Sprintf("Output %q holds a signed link; it was not stored.", name))
				continue
			}
			check()
			if checkErr != nil {
				lines = append(lines, fmt.Sprintf("Output %q could not be checked against the secrets of the run (%s); it was not stored.", name, checkErr))
				continue
			}
			if holds != nil && (holds(raw) || holds(value)) {
				lines = append(lines, fmt.Sprintf("Output %q holds the value of a secret; it was not stored.", name))
				continue
			}
		}
		if cut {
			lines = append(lines, fmt.Sprintf("Output %q was cut to %d characters.", name, spec.MaxOutputValueLength))
		}
		settled[name] = value
	}
	return settled, lines
}
