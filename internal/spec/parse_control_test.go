package spec

import (
	"strings"
	"testing"
)

func TestTitlesAndLabelsRefuseControlCharacters(t *testing.T) {
	step := "  - {name: a, use: cf-invalidation, group: site, distribution: \"arn:aws:cloudfront::111111111111:distribution/E1\", paths: [/a]}\n"
	titled := strings.Replace(jobYAML(siteGroup, step), "title: Frontend", "title: \"Front\\x1b[2Jend\"", 1)
	_, problems := ParseJob("x", []byte(titled))
	expectProblem(t, problems, "title must not contain control characters")

	labelled := strings.Replace(jobYAML("  site:\n    label: \"Si\\ate\"\n    services: [site]\n", step), "title: Frontend", "title: Frontend", 1)
	_, problems = ParseJob("x", []byte(labelled))
	expectProblem(t, problems, "group label must not contain control characters")
}
