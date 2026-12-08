package spec

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const bothGroup = `  both:
    services: [api, site]
`

func TestStepWhenParses(t *testing.T) {
	steps := "  - name: invalidate\n    use: cf-invalidation\n    group: site\n    distribution: \"arn:aws:cloudfront::111111111111:distribution/E1\"\n    when: '{label} == \"prod\"'\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, _ := job.Step("invalidate")
	if step.When != `{label} == "prod"` {
		t.Errorf("When = %q", step.When)
	}
}

func TestStepWhenParseRejections(t *testing.T) {
	const base = "  - name: x\n    use: ecs-restart\n    group: site\n"
	cases := []struct{ name, when, fragment string }{
		{"syntax", `when: '{label} "prod"'`, `step "x": when: expected == or != after {label}`},
		{"version", `when: '{version} == "1"'`, `step "x": when cannot use {version}: it is decided for an environment and a service, before a version is chosen`},
		{"run", `when: '{run} == "1"'`, `step "x": when cannot use {run}: it is decided for an environment and a service, before a run exists`},
		{"unquoted whole line", `when: {label} == "prod"`, `when must be a quoted text, for example when: '{label} == "prod"'`},
		{"flow mapping", `when: {label}`, `step "x": when must be a quoted text, for example when: '{label} == "prod"'`},
		{"list", `when: ["a"]`, `step "x": when must be a quoted text`},
		{"number", `when: 5`, `step "x": when must be a quoted text`},
		{"empty", `when: ""`, `step "x": when: must not be empty`},
		{"two lines", "when: |\n      {label} == \"a\"\n      or {label} == \"b\"", `step "x": when: must be on one line`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, base+"    "+tc.when+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestStepRunsFor(t *testing.T) {
	values := map[string]string{"label": "prod"}
	plain := ServiceEnv{}
	cases := []struct {
		name string
		step Step
		env  ServiceEnv
		want bool
	}{
		{"no when", Step{Use: "ecs-restart"}, plain, true},
		{"when true", Step{Use: "ecs-restart", When: `{label} == "prod"`}, plain, true},
		{"when false", Step{Use: "ecs-restart", When: `{label} == "dev"`}, plain, false},
		{"ec2 without block, when true", Step{Use: "ec2-action", When: `{label} == "prod"`}, plain, false},
		{"rds without block, when true", Step{Use: "rds-action", When: `{label} == "prod"`}, plain, false},
		{"rds with block, when false", Step{Use: "rds-action", When: `{label} == "dev"`}, ServiceEnv{RDS: &TagSelector{}}, false},
		{"rds with block, when true", Step{Use: "rds-action", When: `{label} == "prod"`}, ServiceEnv{RDS: &TagSelector{}}, true},
		{"ssm-command without block, when true", Step{Use: "ssm-command", When: `{label} == "prod"`}, plain, false},
	}
	for _, tc := range cases {
		got, err := tc.step.RunsFor(tc.env, values)
		if err != nil || got != tc.want {
			t.Errorf("%s: RunsFor = %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
	if _, err := (Step{Use: "ecs-restart", When: `{nope} == "x"`}).RunsFor(plain, values); err == nil {
		t.Error("an unknown placeholder must be an error")
	}
}

func TestStepWhenValidation(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	const restart = "  - name: x\n    use: ecs-restart\n    group: both\n    when: '%s'\n"
	const checkout = "  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: app%s}\n"
	const build = "  - {name: build, use: run-code, group: site, image: n:1, code: x, path: app, keep: [dist], needs: [co]%s}\n"
	cases := []struct {
		name, groups, steps, fragment string // fragment "" means valid
	}{
		{"unknown placeholder", bothGroup, strings.Replace(restart, "%s", `{nope} == "x"`, 1), `step "x", service "api" in environment "dev-1": when: unknown placeholder {nope}`},
		{"var missing for one service", bothGroup, strings.Replace(restart, "%s", `{bucket} == "site-dev"`, 1), `step "x", service "api" in environment "dev-1": when: unknown placeholder {bucket}`},
		{"never runs", siteGroup, "  - {name: x, use: verify, group: site, url: \"http://example.com\", when: '{label} == \"Prod\"'}\n", `step "x" never runs: its when is false for every service of group "site" in every environment the job may run in`},
		{"ecs fields are checked where when is true", bothGroup, strings.Replace(restart, "%s", `{label} == "dev"`, 1), `step "x" uses ecs-restart, but service "site" has no ecs_service in environment "dev-1"`},
		{"ecs fields are not checked where when is false", bothGroup, strings.Replace(restart, "%s", `{service} == "api"`, 1), ""},
		{"writer skipped where the reader runs", siteGroup, fmt.Sprintf(checkout, `, when: '{label} == "prod"'`) + fmt.Sprintf(build, ""), `step "build" reads "app" from the workspace, but step "co", which writes it, is skipped by its when for service "site" in environment "dev-1"`},
		{"reader and writer with the same when", siteGroup, fmt.Sprintf(checkout, `, when: '{label} == "prod"'`) + fmt.Sprintf(build, `, when: '{label} == "prod"'`), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(tc.groups, tc.steps)))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want no problem, got: %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestUnquotedWhenHintOnlyForAStepsWhen(t *testing.T) {
	const header = "apiVersion: yumdrake/v1\nkind: Job\njob: j\ntitle: J\nfolder: F\nenvironment:\n  labels: [dev]\ngroups:\n  g:\n    services: [site]\n"
	cases := []struct {
		name, text string
		want       string // "" means no hint at all
	}{
		{"step with its name before", header + "steps:\n  - name: x\n    use: ecs-restart\n    group: g\n    when: {label} == \"prod\"\n",
			`step "x": when must be a quoted text, for example when: '{label} == "prod"'`},
		{"step with its name after", header + "steps:\n  - when: {label} == \"prod\"\n    name: \"y\"\n    use: ecs-restart\n    group: g\n",
			`step "y": when must be a quoted text, for example when: '{label} == "prod"'`},
		{"step without a readable name", header + "steps:\n  - use: ecs-restart\n    group: g\n    when: {label} == \"prod\"\n",
			`when must be a quoted text, for example when: '{label} == "prod"'`},
		{"approval when with an unrelated YAML error", header + "approval:\n  when:\n    labels: [dev]\n  expires: {oops\nsteps:\n  - name: x\n    use: ecs-restart\n    group: g\n", ""},
		{"a when with a value in approval", header + "approval:\n  when: {labels: [dev]}\n  bad: [\nsteps: []\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/j.yaml", []byte(tc.text))
			text := problemsText(problems)
			if tc.want == "" {
				if strings.Contains(text, "when must be a quoted text") {
					t.Errorf("unexpected hint:\n%s", text)
				}
				return
			}
			if !strings.Contains(text, tc.want) {
				t.Errorf("want %q in:\n%s", tc.want, text)
			}
			if tc.name != "step without a readable name" && !strings.Contains(text, "invalid YAML") {
				t.Errorf("the YAML error itself must stay:\n%s", text)
			}
		})
	}
}

// Two writers of one path that never run for the same service do not need to
// wait for each other.
func TestTwoWorkspaceWritersThatNeverRunTogetherAreAccepted(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	const writers = "  - {name: checkout-prod, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: app, when: '{label} == \"prod\"'}\n" +
		"  - {name: checkout-dev, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: app, when: '{label} != \"prod\"'}\n"
	const build = "  - {name: build, use: run-code, group: site, image: n:1, code: x, path: app, keep: [dist], needs: [checkout-prod, checkout-dev]}\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, writers+build)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Errorf("writers that never run together are valid, got: %v", problems)
	}

	// Writers that do run together in some environment are still refused.
	const together = "  - {name: checkout-a, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: app}\n" +
		"  - {name: checkout-b, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: app, when: '{label} == \"prod\"'}\n"
	const reader = "  - {name: build, use: run-code, group: site, image: n:1, code: x, path: app, keep: [dist], needs: [checkout-a, checkout-b]}\n"
	job, problems = ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, together+reader)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), `step "build" reads "app" from the workspace, but steps "checkout-a" and "checkout-b" both write it and neither waits for the other`)
}

// A job stored before when existed decodes with no condition and runs as before.
func TestStoredStepWithoutWhenDecodesAndRuns(t *testing.T) {
	var job Job
	stored := `{"id":"old","steps":[{"name":"x","use":"ecs-restart","group":"g","max_parallel":0,"timeout":0,"needs":[],"line":3}]}`
	if err := json.Unmarshal([]byte(stored), &job); err != nil {
		t.Fatal(err)
	}
	if job.Steps[0].When != "" {
		t.Errorf("When = %q", job.Steps[0].When)
	}
	if runs, err := job.Steps[0].RunsFor(ServiceEnv{}, map[string]string{}); err != nil || !runs {
		t.Errorf("RunsFor = %v, %v; want true", runs, err)
	}
	encoded, _ := json.Marshal(job.Steps[0])
	if strings.Contains(string(encoded), `"when"`) {
		t.Errorf("a step without when must not encode one: %s", encoded)
	}
}

func TestWhenIsAcceptedOnSlackMessageAndOnARetriedStep(t *testing.T) {
	steps := "  - name: check\n    use: verify\n    group: site\n    url: \"https://{service}.example.com/health\"\n    when: '{label} == \"prod\"'\n    retry:\n      attempts: 3\n" +
		"  - name: tell\n    use: slack-message\n    group: site\n    channel: \"#ops\"\n    text: \"{service} is live\"\n    when: '{label} == \"prod\"'\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	check, _ := job.Step("check")
	tell, _ := job.Step("tell")
	if check.When == "" || check.Retry == nil || tell.When == "" {
		t.Errorf("check = %+v, tell = %+v: when and retry must both be kept", check, tell)
	}
}
