package spec

import (
	"strings"
	"testing"
)

const ecsGroup = "  backends:\n    services: [api]\n"

func TestEcsScaleAndRunTaskParse(t *testing.T) {
	steps := `  - {name: up, use: ecs-scale, group: backends, desired: 6}
  - {name: lo, use: ecs-scale, group: backends, min: 2}
  - {name: hi, use: ecs-scale, group: backends, max: "{workers_max}"}
  - {name: all, use: ecs-scale, group: backends, min: 1, desired: 2, max: 4, timeout: 5m}
  - {name: migrate, use: ecs-run-task, group: backends, command: ["./manage", "migrate", "--env={env}", "{{literal}}"], container: app, timeout: 10m}
  - {name: bare, use: ecs-run-task, group: backends, command: [./manage]}
`
	job, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(ecsGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if up, _ := job.Step("up"); up.Desired != "6" || up.Min != "" || up.Max != "" {
		t.Errorf("up = %+v", up)
	}
	if hi, _ := job.Step("hi"); hi.Max != "{workers_max}" {
		t.Errorf("hi = %+v", hi)
	}
	migrate, _ := job.Step("migrate")
	if got := strings.Join(migrate.Command, "|"); got != "./manage|migrate|--env={env}|{{literal}}" || migrate.Container != "app" {
		t.Errorf("migrate = %+v", migrate)
	}
	if bare, _ := job.Step("bare"); bare.Container != "" || len(bare.Command) != 1 {
		t.Errorf("bare = %+v", bare)
	}
	if job.GroupNeedsVersion("backends") {
		t.Error("neither ecs-scale nor ecs-run-task makes a group need a version")
	}
}

func TestEcsScaleAndRunTaskParseRejections(t *testing.T) {
	items := make([]string, 51)
	for i := range items {
		items[i] = "a"
	}
	cases := []struct{ name, step, fragment string }{
		{"scale without a size", "{name: a, use: ecs-scale, group: backends}", `step "a" has none of min, max, desired`},
		{"scale min negative", "{name: a, use: ecs-scale, group: backends, min: -1}", "min is -1, must be between 0 and 10000"},
		{"scale desired too big", "{name: a, use: ecs-scale, group: backends, desired: 10001}", "desired is 10001, must be between 0 and 10000"},
		{"scale max junk", "{name: a, use: ecs-scale, group: backends, max: lots}", "max must be a whole number or a placeholder"},
		{"scale with do", "{name: a, use: ecs-scale, group: backends, desired: 1, do: set}", "do is only allowed on"},
		{"scale with command", "{name: a, use: ecs-scale, group: backends, desired: 1, command: [x]}", `command is only allowed on ecs-run-task and ssm-command steps, but step "a" uses "ecs-scale"`},
		{"min on restart", "{name: a, use: ecs-restart, group: backends, min: 1}", `min is only allowed on asg-action and ecs-scale and eks-nodegroup and k8s-scale steps, but step "a" uses "ecs-restart"`},
		{"desired on run-task", "{name: a, use: ecs-run-task, group: backends, command: [x], desired: 1}", "desired is only allowed on asg-action and ecs-scale and eks-nodegroup steps"},
		{"container on restart", "{name: a, use: ecs-restart, group: backends, container: app}", `container is only allowed on ecs-run-task steps, but step "a" uses "ecs-restart"`},
		{"run-task without command", "{name: a, use: ecs-run-task, group: backends}", `missing required field "command"`},
		{"empty command", "{name: a, use: ecs-run-task, group: backends, command: []}", "command must not be empty"},
		{"command not a list", "{name: a, use: ecs-run-task, group: backends, command: ./manage}", "command must be a list"},
		{"too many items", "{name: a, use: ecs-run-task, group: backends, command: [" + strings.Join(items, ",") + "]}", "command has 51 entries, at most 50 are allowed"},
		{"item too long", "{name: a, use: ecs-run-task, group: backends, command: [" + strings.Repeat("x", 1025) + "]}", "command item is 1025 characters, at most 1024 are allowed"},
		{"empty item", "{name: a, use: ecs-run-task, group: backends, command: [./manage, \"\"]}", "command item must not be empty"},
		{"bad placeholder in item", "{name: a, use: ecs-run-task, group: backends, command: [\"{x\"]}", "unclosed"},
		{"empty container", "{name: a, use: ecs-run-task, group: backends, command: [x], container: \"\"}", "container must not be empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(ecsGroup, "  - "+tc.step+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

const ecsApiService = `apiVersion: yumdrake/v1
kind: Service
name: api
environments:
  dev-1:
    ecs_service: arn:aws:ecs:eu-central-1:111111111111:service/c/api
    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/api
    vars:
      workers_max: "4"
      junk: "abc"
      long: "` + "{LONG}" + `"
`

const ecsBareService = `apiVersion: yumdrake/v1
kind: Service
name: bare
environments:
  dev-1:
    vars:
      workers_max: "4"
`

func TestEcsScaleAndRunTaskValidation(t *testing.T) {
	envs, problems := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	var parsed []Service
	for name, text := range map[string]string{
		"api":  strings.Replace(ecsApiService, "{LONG}", strings.Repeat("y", 250), 1),
		"bare": ecsBareService,
	} {
		service, problems := ParseService("services/"+name+".yaml", []byte(text))
		if len(problems) > 0 {
			t.Fatalf("service %s: %v", name, problems)
		}
		parsed = append(parsed, service)
	}
	inv, problems := BuildInventory("accounts.yaml", envs, parsed)
	if len(problems) > 0 {
		t.Fatalf("inventory: %v", problems)
	}
	bare := "  backends:\n    services: [bare]\n"
	cases := []struct{ name, groups, step, fragment string }{
		{"scale min above max", ecsGroup, "{name: a, use: ecs-scale, group: backends, min: 3, max: 2}", "min 3 is above max 2"},
		{"scale desired above max", ecsGroup, "{name: a, use: ecs-scale, group: backends, desired: 5, max: 2}", "desired 5 is above max 2"},
		{"scale placeholder fills to junk", ecsGroup, "{name: a, use: ecs-scale, group: backends, min: \"{junk}\"}", `min "abc" is not a whole number between 0 and 10000 once the placeholders are filled in`},
		{"scale placeholder ok", ecsGroup, "{name: a, use: ecs-scale, group: backends, max: \"{workers_max}\"}", ""},
		{"scale needs ecs", bare, "{name: a, use: ecs-scale, group: backends, desired: 1}", `step "a" uses ecs-scale, but service "bare" has no ecs_service in environment "dev-1"`},
		{"run-task needs ecs", bare, "{name: a, use: ecs-run-task, group: backends, command: [x]}", `step "a" uses ecs-run-task, but service "bare" has no ecs_service in environment "dev-1"`},
		{"run-task item grows past 1024", ecsGroup, "{name: a, use: ecs-run-task, group: backends, command: [\"{long}" + strings.Repeat("z", 800) + "\"]}", "command item 0 is 1050 characters once the placeholders are filled in, at most 1024 are allowed"},
		{"run-task fine", ecsGroup, "{name: a, use: ecs-run-task, group: backends, command: [\"./manage\", \"--max={workers_max}\"]}", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(tc.groups, "  - "+tc.step+"\n")))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want valid, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

// Review focus 5: each item is filled on its own and the list stays a list; text
// that looks like a placeholder through {{ is literal, and values are never rescanned.
func TestRunTaskCommandItemsAreFilledPerItemAndStayAList(t *testing.T) {
	step := Step{Use: "ecs-run-task", Command: []string{"./manage", "--env={env}", "{{not_a_placeholder}}", "a  b {version}", "{x}"}}
	if !step.UsesPlaceholder("version") || step.UsesPlaceholder("not_a_placeholder") {
		t.Error("UsesPlaceholder must look at every item and ignore {{ }}")
	}
	filled, err := step.Expand(map[string]string{"env": "prod", "version": "1.2.3", "x": "{version} {{y}}"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"./manage", "--env=prod", "{not_a_placeholder}", "a  b 1.2.3", "{version} {{y}}"}
	if strings.Join(filled.Command, "\x00") != strings.Join(want, "\x00") || len(filled.Command) != 5 {
		t.Errorf("command = %q, want %q", filled.Command, want)
	}
	if step.Command[1] != "--env={env}" {
		t.Error("Expand changed the step it was called on")
	}
	if _, err := (Step{Use: "ecs-run-task", Command: []string{"{nope}"}}).Expand(map[string]string{}); err == nil || !strings.Contains(err.Error(), "command[0]") {
		t.Errorf("an unknown placeholder must name the item: %v", err)
	}
}

func TestRetryOnEcsScaleAndEcsRunTask(t *testing.T) {
	job, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(ecsGroup, "  - {name: up, use: ecs-scale, group: backends, desired: 6, retry: {attempts: 3}}\n")))
	if len(problems) > 0 {
		t.Fatalf("ecs-scale sets a desired count and is safe to repeat: %v", problems)
	}
	if step, _ := job.Step("up"); step.Retry == nil || step.Retry.Attempts != 3 {
		t.Errorf("up = %+v", step)
	}
	_, problems = ParseJob("jobs/api.yaml", []byte(jobYAML(ecsGroup, "  - {name: migrate, use: ecs-run-task, group: backends, command: [./manage], retry: {attempts: 3}}\n")))
	want := "retry is not allowed on ecs-run-task steps: repeating them is not known to be safe"
	if len(problems) != 1 || !strings.Contains(problems[0].Message, want) {
		t.Fatalf("problems = %v, want %q", problems, want)
	}
}

func TestEntrypoint(t *testing.T) {
	eleven := strings.TrimSuffix(strings.Repeat("a,", 11), ",")
	runTask := func(entrypoint string) string {
		return "{name: x, use: ecs-run-task, group: backends, command: [y], entrypoint: " + entrypoint + "}"
	}
	const noPlaceholders = `step "x": entrypoint is written out: it takes no placeholders`
	cases := []struct{ name, step, fragment string }{
		{"only on ecs-run-task", `{name: x, use: run-code, group: backends, image: "alpine:3.20", code: "true", entrypoint: [poetry]}`, `entrypoint is only allowed on ecs-run-task steps, but step "x" uses "run-code"`},
		{"empty list", runTask("[]"), `step "x": entrypoint`},
		{"eleven items", runTask("[" + eleven + "]"), `step "x": entrypoint`},
		{"item of 1025 characters", runTask("[" + strings.Repeat("x", 1025) + "]"), `step "x": entrypoint`},
		{"placeholder {env}", runTask(`["{env}"]`), noPlaceholders},
		{"placeholder {input.x}", runTask(`["{input.x}"]`), noPlaceholders},
		{"placeholder {steps.a.b}", runTask(`["{steps.a.b}"]`), noPlaceholders},
		{"placeholder {{literal}}", runTask(`["{{literal}}"]`), noPlaceholders},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(ecsGroup, "  - "+tc.step+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}

	t.Run("parsed", func(t *testing.T) {
		steps := `  - {name: migrate, use: ecs-run-task, group: backends, entrypoint: [poetry], command: [run, migrations]}
`
		job, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(ecsGroup, steps)))
		if len(problems) > 0 {
			t.Fatalf("parse: %v", problems)
		}
		migrate, _ := job.Step("migrate")
		if got := strings.Join(migrate.Entrypoint, "|"); got != "poetry" || strings.Join(migrate.Command, "|") != "run|migrations" {
			t.Errorf("migrate = %+v", migrate)
		}
	})
}
