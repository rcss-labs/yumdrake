package spec

import (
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
