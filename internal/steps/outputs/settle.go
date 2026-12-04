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
// action (one the action did not find is stored empty, one it invented is
// dropped), each value cleaned and cut to the limits of an output.
//
// A value is data from outside Yumdrake (a function's answer above all), so a
// value that holds a secret (holdsSecret, nil for none) or a signed link is
// stored empty. The lines are for the leg's log; they name the output and never
// repeat a value. The secret is looked for in the value as reported, before it
// is cut, so a cut cannot leave a part of one.
func Settle(use string, values map[string]string, holdsSecret func(string) bool) (map[string]string, []string) {
	names := spec.FixedOutputs(use)
	settled := make(map[string]string, len(names))
	var lines []string
	for _, name := range names {
		raw := values[name]
		switch {
		case raw != "" && holdsSecret != nil && holdsSecret(raw):
			lines = append(lines, fmt.Sprintf("Output %q holds the value of a secret; it was stored empty.", name))
			settled[name] = ""
			continue
		case signedLinkParameter.MatchString(raw):
			lines = append(lines, fmt.Sprintf("Output %q holds a signed link; it was stored empty.", name))
			settled[name] = ""
			continue
		}
		value, cut := spec.CleanOutputValue(raw)
		if value != "" && holdsSecret != nil && holdsSecret(value) {
			lines = append(lines, fmt.Sprintf("Output %q holds the value of a secret; it was stored empty.", name))
			settled[name] = ""
			continue
		}
		if cut {
			lines = append(lines, fmt.Sprintf("Output %q was cut to %d characters.", name, spec.MaxOutputValueLength))
		}
		settled[name] = value
	}
	return settled, lines
}
