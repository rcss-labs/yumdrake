package spec

import (
	"strings"
	"testing"
	"time"
)

func parseSteps(t *testing.T, steps string) (Job, Problems) {
	t.Helper()
	return ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps+"\n")))
}

func TestRetryParsesOnEveryAllowedAction(t *testing.T) {
	allowed := []string{
		"use: verify, url: \"https://x\"",
		"use: git-checkout, repo: example-org/example-app, ref: main, to: app",
		"use: run-code, image: n:1, code: x",
		"use: cf-invalidation, distribution: \"arn:aws:cloudfront::111111111111:distribution/E1\"",
		"use: s3-action, do: get, from: \"s3://bucket/key\", to: app",
		"use: ecs-scale, desired: 3",
		"use: events-rule, do: disable",
	}
	for _, body := range allowed {
		t.Run(body, func(t *testing.T) {
			job, problems := parseSteps(t, "  - {name: a, group: site, "+body+", retry: {attempts: 3, wait: 30s}}")
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			got := job.Steps[0].Retry
			if got == nil || got.Attempts != 3 || got.Wait != 30*time.Second {
				t.Fatalf("retry = %+v", got)
			}
		})
	}
}

func TestRetryWaitDefaultsAndMayBeZero(t *testing.T) {
	job, problems := parseSteps(t, "  - {name: a, use: verify, group: site, url: \"https://x\", retry: {attempts: 2}}\n  - {name: b, use: verify, group: site, url: \"https://x\", retry: {attempts: 2, wait: 0s}}")
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if got := job.Steps[0].Retry.Wait; got != DefaultRetryWait {
		t.Errorf("default wait = %v, want %v", got, DefaultRetryWait)
	}
	if got := job.Steps[1].Retry.Wait; got != 0 {
		t.Errorf("wait 0s = %v, want 0", got)
	}
	if job.Steps[0].Retry.Attempts != 2 {
		t.Errorf("attempts = %d", job.Steps[0].Retry.Attempts)
	}
}

func TestRetryRejections(t *testing.T) {
	cases := []struct{ name, step, fragment string }{
		{"on ecs-deploy", "  - {name: a, use: ecs-deploy, group: site, retry: {attempts: 3}}", "retry is not allowed on ecs-deploy steps: repeating them is not known to be safe"},
		{"on copy-config", "  - {name: a, use: copy-config, group: site, retry: {attempts: 3}}", "retry is not allowed on copy-config steps: repeating them is not known to be safe"},
		{"on s3-action put", "  - {name: a, use: s3-action, do: put, group: site, from: x, to: \"s3://bucket/k\", retry: {attempts: 3}}", "retry is only allowed on s3-action steps with do: get"},
		{"on s3-action delete", "  - {name: a, use: s3-action, do: delete, group: site, target: \"s3://bucket/k/\", retry: {attempts: 3}}", "retry is only allowed on s3-action steps with do: get"},
		{"attempts 1", "  - {name: a, use: verify, group: site, url: \"https://x\", retry: {attempts: 1}}", "attempts is 1, must be between 2 and 5"},
		{"attempts 6", "  - {name: a, use: verify, group: site, url: \"https://x\", retry: {attempts: 6}}", "attempts is 6, must be between 2 and 5"},
		{"missing attempts", "  - {name: a, use: verify, group: site, url: \"https://x\", retry: {wait: 5s}}", `missing required field "attempts"`},
		{"wait 11m", "  - {name: a, use: verify, group: site, url: \"https://x\", retry: {attempts: 3, wait: 11m}}", "retry wait \"11m\" must be between 0s and 10m"},
		{"negative wait", "  - {name: a, use: verify, group: site, url: \"https://x\", retry: {attempts: 3, wait: -1s}}", "retry wait \"-1s\" must be between 0s and 10m"},
		{"bad wait", "  - {name: a, use: verify, group: site, url: \"https://x\", retry: {attempts: 3, wait: soon}}", "not a duration"},
		{"unknown key", "  - {name: a, use: verify, group: site, url: \"https://x\", retry: {attempts: 3, backoff: 2}}", `unknown field "backoff" in retry`},
		{"not a mapping", "  - {name: a, use: verify, group: site, url: \"https://x\", retry: 3}", "retry must be a mapping"},
		{"on slack-message", "  - {name: a, use: slack-message, group: site, channel: \"#x\", text: hi, retry: {attempts: 3}}", "retry is not allowed on slack-message steps"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSteps(t, tc.step)
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestSlackMessageStepParses(t *testing.T) {
	job, problems := parseSteps(t, "  - name: tell\n    use: slack-message\n    group: site\n    channel: \"#support\"\n    text: |\n      {service} {version} is going to {env} (run {run})\n      second line")
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step := job.Steps[0]
	if step.Channel != "#support" || !strings.HasPrefix(step.Text, "{service} {version} is going to {env} (run {run})\nsecond line") {
		t.Fatalf("step = %+v", step)
	}
	if !step.NeedsVersion() {
		t.Error("a text written with {version} needs a version")
	}
	if class, err := step.ChangeClass(); err != nil || class != ChangesNoAccount {
		t.Errorf("change class = %q, %v", class, err)
	}
	if step.UsesWorkspace() {
		t.Error("slack-message does not use the workspace")
	}

	t.Run("a text without {version} needs no version", func(t *testing.T) {
		job, problems := parseSteps(t, "  - {name: tell, use: slack-message, group: site, channel: \"#support\", text: \"hello\"}")
		if len(problems) > 0 {
			t.Fatalf("parse: %v", problems)
		}
		if job.Steps[0].NeedsVersion() {
			t.Error("no {version} in the text: no version needed")
		}
	})
}

func TestSlackMessageRejections(t *testing.T) {
	long := strings.Repeat("x", 2001)
	cases := []struct{ name, step, fragment string }{
		{"channel without hash", "  - {name: a, use: slack-message, group: site, channel: support, text: hi}", `channel "support" must start with #`},
		{"missing channel", "  - {name: a, use: slack-message, group: site, text: hi}", `missing required field "channel"`},
		{"missing text", "  - {name: a, use: slack-message, group: site, channel: \"#x\"}", `missing required field "text"`},
		{"empty text", "  - {name: a, use: slack-message, group: site, channel: \"#x\", text: \"\"}", "text must not be empty"},
		{"too long text", "  - {name: a, use: slack-message, group: site, channel: \"#x\", text: \"" + long + "\"}", "text is 2001 characters, at most 2000 are allowed"},
		{"bad placeholder", "  - {name: a, use: slack-message, group: site, channel: \"#x\", text: \"{oops\"}", "unclosed"},
		{"channel on verify", "  - {name: a, use: verify, group: site, url: \"https://x\", channel: \"#x\"}", "channel is only allowed on slack-message"},
		{"text on run-code", "  - {name: a, use: run-code, group: site, image: n:1, code: x, text: hi}", "text is only allowed on slack-message"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSteps(t, tc.step)
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestRetryIsRefusedWhereRepeatingIsNotKnownToBeSafe(t *testing.T) {
	cases := []struct{ name, file, groups, steps, use string }{
		{"http-request", "jobs/frontend.yaml", siteGroup, httpStepText(append([]string{"retry: {attempts: 2}"}, httpValidFields...)...), "http-request"},
		{"log-check", "jobs/api.yaml", logsGroup, "  - {name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m, retry: {attempts: 2}}\n", "log-check"},
		{"lambda-deploy", "jobs/fns.yaml", fnGroup, "  - {name: a, use: lambda-deploy, group: fns, retry: {attempts: 3}}\n", "lambda-deploy"},
		{"lambda-invoke", "jobs/fns.yaml", fnGroup, "  - {name: a, use: lambda-invoke, group: fns, retry: {attempts: 3}}\n", "lambda-invoke"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob(tc.file, []byte(jobYAML(tc.groups, tc.steps)))
			want := "retry is not allowed on " + tc.use + " steps: repeating them is not known to be safe"
			if len(problems) != 1 || !strings.Contains(problems[0].Message, want) {
				t.Fatalf("problems = %v, want %q", problems, want)
			}
		})
	}
}
