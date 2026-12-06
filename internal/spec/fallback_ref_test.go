package spec

import (
	"strings"
	"testing"
)

func TestGitCheckoutFallbackRef(t *testing.T) {
	checkout := func(extra string) string {
		return jobYAML(siteGroup, "  - {name: co, use: git-checkout, group: site, repo: example-org/app, ref: \"{version}\", to: app"+extra+"}\n")
	}
	job, problems := ParseJob("jobs/site.yaml", []byte(checkout(", fallback_ref: dev")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if job.Steps[0].FallbackRef != "dev" {
		t.Errorf("FallbackRef = %q, want dev", job.Steps[0].FallbackRef)
	}
	if job, problems := ParseJob("jobs/site.yaml", []byte(checkout(""))); len(problems) > 0 || job.Steps[0].FallbackRef != "" {
		t.Errorf("without the field: %q, %v", job.Steps[0].FallbackRef, problems)
	}

	for name, tc := range map[string]struct{ text, want string }{
		"a name a branch cannot have": {checkout(`, fallback_ref: "my branch"`), "fallback_ref"},
		"a placeholder":               {checkout(`, fallback_ref: "{version}"`), "fallback_ref"},
		"on another action":           {jobYAML(siteGroup, "  - {name: r, use: ecs-restart, group: site, fallback_ref: dev}\n"), "fallback_ref"},
	} {
		_, problems := ParseJob("jobs/site.yaml", []byte(tc.text))
		found := false
		for _, problem := range problems {
			found = found || strings.Contains(problem.Message, tc.want)
		}
		if !found {
			t.Errorf("%s: problems = %v, want one about %q", name, problems, tc.want)
		}
	}
}
