package spec

import (
	"testing"
	"time"
)

func batchStep(batch string) string {
	return "  - {name: a, use: verify, group: site, url: \"https://x\", batch: " + batch + "}"
}

func TestBatchParsesSizeAndWait(t *testing.T) {
	job, problems := parseSteps(t, batchStep("{size: 2, wait: 2m}"))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	got := job.Steps[0].Batch
	if got == nil || *got != (Batch{Size: 2, Wait: 2 * time.Minute}) {
		t.Fatalf("batch = %+v, want &Batch{Size:2, Wait:2*time.Minute}", got)
	}
}

func TestBatchWaitDefaultsToZero(t *testing.T) {
	job, problems := parseSteps(t, batchStep("{size: 3}"))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if got := job.Steps[0].Batch; got == nil || got.Size != 3 || got.Wait != 0 {
		t.Fatalf("batch = %+v, want size 3 and wait 0", got)
	}
}

func TestBatchWaitMayBeAnHour(t *testing.T) {
	job, problems := parseSteps(t, batchStep("{size: 1, wait: 1h}"))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if got := job.Steps[0].Batch; got == nil || got.Wait != time.Hour {
		t.Fatalf("batch = %+v, want wait 1h", got)
	}
}

func TestBatchAcceptedOnActions(t *testing.T) {
	steps := []string{
		"  - {name: a, use: ecs-deploy, group: site, batch: {size: 2}}",
		"  - {name: a, use: verify, group: site, url: \"https://x\", batch: {size: 2}}",
		"  - {name: a, use: slack-message, group: site, channel: \"#x\", text: hi, batch: {size: 2}}",
	}
	for _, step := range steps {
		if _, problems := parseSteps(t, step); len(problems) > 0 {
			t.Errorf("%s: %v", step, problems)
		}
	}
}

func TestBatchRejections(t *testing.T) {
	cases := []struct{ name, step, fragment string }{
		{"not a mapping", batchStep("3"), "batch must be a mapping"},
		{"missing size", batchStep("{wait: 2m}"), `missing required field "size"`},
		{"unknown key", batchStep("{size: 2, backoff: 2}"), `unknown field "backoff" in batch`},
		{"size 0", batchStep("{size: 0}"), "batch size is 0, must be between 1 and 100"},
		{"size 101", batchStep("{size: 101}"), "batch size is 101, must be between 1 and 100"},
		{"bad wait", batchStep("{size: 2, wait: soon}"), `batch wait "soon" is not a duration such as 30s or 2m`},
		{"wait 2h", batchStep("{size: 2, wait: 2h}"), `batch wait "2h" must be between 0s and 1h`},
		{"with max_parallel", "  - {name: deploy, use: verify, group: site, url: \"https://x\", max_parallel: 2, batch: {size: 2}}", `step "deploy" sets both batch and max_parallel: batch runs a few services at a time and stops at a failure, max_parallel only limits how many run at once. Use one`},
		{"on run-job", "  - {name: frontends, use: run-job, job: deploy-frontends, versions: same, batch: {size: 2}}", "batch is not allowed on run-job steps: the step makes a single leg for the run"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSteps(t, tc.step)
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestBatchRefusedInAfterRunBlocks(t *testing.T) {
	for _, block := range []string{PhaseOnFailure, PhaseOnSuccess, PhaseAlways} {
		t.Run(block, func(t *testing.T) {
			steps := "  - {name: a, use: verify, group: site, url: \"https://x\"}\n"
			body := "  steps:\n    - {name: b, use: verify, group: site, url: \"https://x\", batch: {size: 2}}\n"
			_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)+block+":\n"+body))
			expectProblem(t, problems, "batch is not allowed on steps of "+block+": they run after the run and are not rolled out in batches")
		})
	}
}
