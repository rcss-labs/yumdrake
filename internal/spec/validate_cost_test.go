package spec

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// runCodeChain is a job of n run-code steps that each read and keep the same
// workspace path and need the step before: the worst case for the workspace
// analysis (every step has all earlier steps as writers).
func runCodeChain(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		needs := ""
		if i > 0 {
			needs = fmt.Sprintf(", needs: [w%d]", i-1)
		}
		fmt.Fprintf(&b, "  - {name: w%d, use: run-code, group: site, image: n:1, code: x, path: a, keep: [a]%s}\n", i, needs)
	}
	return jobYAML(siteGroup, b.String())
}

func TestValidatingALongChainOfWorkspaceStepsStaysFast(t *testing.T) {
	for _, n := range []int{150, 200} {
		job, problems := ParseJob("jobs/chain.yaml", []byte(runCodeChain(n)))
		if len(problems) > 0 {
			t.Fatalf("%d steps: parse: %v", n, problems)
		}
		start := time.Now()
		_ = ValidateJob(job, Inventory{})
		took := time.Since(start)
		t.Logf("%d chained steps validated in %s", n, took)
		if took > 2*time.Second {
			t.Errorf("validating %d chained steps took %s, want under 2s", n, took)
		}
	}
}

func TestListsOverTheirLimitAreProblems(t *testing.T) {
	repeat := func(format string, n int) string {
		var b strings.Builder
		for i := 0; i < n; i++ {
			fmt.Fprintf(&b, format, i)
		}
		return b.String()
	}
	const invalidation = "use: cf-invalidation, group: site, distribution: \"arn:aws:cloudfront::111111111111:distribution/E1\", paths: [/a]"
	steps := repeat("  - {name: s%d, "+invalidation+"}\n", 201)
	_, problems := ParseJob("jobs/a.yaml", []byte(jobYAML(siteGroup, steps)))
	expectProblem(t, problems, "steps has 201 entries, at most 200 are allowed")

	needs := "[" + strings.TrimSuffix(repeat("n%d, ", 51), ", ") + "]"
	_, problems = ParseJob("jobs/a.yaml", []byte(jobYAML(siteGroup, "  - {name: a, "+invalidation+", needs: "+needs+"}\n")))
	expectProblem(t, problems, "needs has 51 entries, at most 50 are allowed")

	groups := repeat("  g%d:\n    services: [site]\n", 101)
	_, problems = ParseJob("jobs/a.yaml", []byte(jobYAML(groups, "  - {name: a, "+invalidation+"}\n")))
	expectProblem(t, problems, "groups has 101 entries, at most 100 are allowed")

	services := "[" + strings.TrimSuffix(repeat("s%d, ", 201), ", ") + "]"
	_, problems = ParseJob("jobs/a.yaml", []byte(jobYAML("  site:\n    services: "+services+"\n", "  - {name: a, "+invalidation+"}\n")))
	expectProblem(t, problems, "group services has 201 entries, at most 200 are allowed")

	keep := "[" + strings.TrimSuffix(repeat("k%d, ", 101), ", ") + "]"
	_, problems = ParseJob("jobs/a.yaml", []byte(jobYAML(siteGroup, "  - {name: a, use: run-code, group: site, image: n:1, code: x, keep: "+keep+"}\n")))
	expectProblem(t, problems, "keep has 101 entries, at most 100 are allowed")
}
