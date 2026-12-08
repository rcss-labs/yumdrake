package spec

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// ssmStep is one ssm-command step of the box group, as a line of the steps list.
func ssmStep(fields string) string {
	return "  - {name: a, use: ssm-command, group: box, " + fields + "}\n"
}

func parseSSMJob(t *testing.T, steps string) (Job, Problems) {
	t.Helper()
	return ParseJob("jobs/box.yaml", []byte(jobYAML(boxGroup, steps)))
}

func TestSSMCommandParses(t *testing.T) {
	job, problems := parseSSMJob(t, ssmStep(`command: "echo hi", env: {GREETING: hello}, max_concurrency: 5, timeout: 5m`))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, ok := job.Step("a")
	if !ok {
		t.Fatal("step a is missing")
	}
	if step.Shell != "echo hi" || step.Command != nil {
		t.Errorf("Shell = %q, Command = %v", step.Shell, step.Command)
	}
	if step.Env["GREETING"] != "hello" || len(step.Env) != 1 {
		t.Errorf("Env = %v", step.Env)
	}
	if step.MaxConcurrency != 5 || step.Timeout != 5*time.Minute {
		t.Errorf("MaxConcurrency = %d, Timeout = %v", step.MaxConcurrency, step.Timeout)
	}

	job, problems = parseSSMJob(t, "  - name: a\n    use: ssm-command\n    group: box\n    command: |\n      set -e\n      echo done\n")
	if len(problems) > 0 {
		t.Fatalf("block scalar: %v", problems)
	}
	if step, _ := job.Step("a"); step.Shell != "set -e\necho done\n" {
		t.Errorf("block Shell = %q", step.Shell)
	}
}

func TestSSMCommandListRefused(t *testing.T) {
	_, problems := parseSSMJob(t, ssmStep(`command: [echo, hi]`))
	expectProblem(t, problems, "command of an ssm-command step is one text, not a list: write the lines in a block (command: |)")
}

func TestSSMCommandLength(t *testing.T) {
	cases := []struct {
		name, command, fragment string
	}{
		{"empty", `""`, "command must not be empty"},
		{"8000 characters", `"` + strings.Repeat("x", 8000) + `"`, ""},
		{"8001 characters", `"` + strings.Repeat("x", 8001) + `"`, "command is 8001 characters, at most 8000 are allowed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSSMJob(t, ssmStep("command: "+tc.command))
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

func TestSSMCommandNUL(t *testing.T) {
	_, problems := parseSSMJob(t, ssmStep(`command: "echo a\0b"`))
	expectProblem(t, problems, "NUL")
}

func TestSSMCommandEnvLimit(t *testing.T) {
	envWith := func(count int) string {
		entries := make([]string, 0, count)
		for i := 0; i < count; i++ {
			entries = append(entries, fmt.Sprintf("VAR%02d: x", i))
		}
		return "env: {" + strings.Join(entries, ", ") + "}"
	}
	if _, problems := parseSSMJob(t, ssmStep("command: x, "+envWith(20))); len(problems) > 0 {
		t.Fatalf("20 entries: %v", problems)
	}
	_, problems := parseSSMJob(t, ssmStep("command: x, "+envWith(21)))
	expectProblem(t, problems, "env has 21 entries, at most 20 are allowed")
}

func TestSSMCommandEnvRules(t *testing.T) {
	cases := []struct {
		name, env, fragment string
	}{
		{"lower case name", "{api_url: x}", `env name "api_url" is invalid`},
		{"YD_ name", "{YD_X: x}", "YD_"},
		{"value of 4097 bytes", "{A: " + strings.Repeat("x", 4097) + "}", "at most 4096 are allowed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSSMJob(t, ssmStep("command: x, env: "+tc.env))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestSSMCommandMaxConcurrency(t *testing.T) {
	cases := []struct {
		name, value, fragment string
	}{
		{"zero", "0", "max_concurrency is 0, must be between 1 and 50"},
		{"one", "1", ""},
		{"fifty", "50", ""},
		{"fifty-one", "51", "max_concurrency is 51, must be between 1 and 50"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSSMJob(t, ssmStep("command: x, max_concurrency: "+tc.value))
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want valid, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
	job, problems := parseSSMJob(t, ssmStep("command: x"))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if step, _ := job.Step("a"); step.MaxConcurrency != 1 {
		t.Errorf("default MaxConcurrency = %d, want 1", step.MaxConcurrency)
	}
}

func TestSSMCommandTimeout(t *testing.T) {
	cases := []struct {
		name, value, fragment string
	}{
		{"29 seconds", "29s", "timeout 29s is outside 30s to 1h on an ssm-command step"},
		{"30 seconds", "30s", ""},
		{"one hour", "1h", ""},
		{"61 minutes", "61m", "timeout 1h1m0s is outside 30s to 1h on an ssm-command step"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSSMJob(t, ssmStep("command: x, timeout: "+tc.value))
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want valid, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
	job, problems := parseSSMJob(t, ssmStep("command: x"))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if step, _ := job.Step("a"); step.Timeout != 10*time.Minute {
		t.Errorf("default Timeout = %v, want 10m", step.Timeout)
	}
}

func TestSSMCommandRefusedFields(t *testing.T) {
	cases := []struct {
		name, field, fragment string
	}{
		{"retry", "retry: {attempts: 2}", "retry is not allowed on ssm-command steps: repeating them is not known to be safe"},
		{"secrets", "secrets: {T: npm_token}", "secrets is only allowed on run-code and http-request steps"},
		{"outputs", "outputs: [tag]", "outputs is only allowed on run-code steps"},
		{"do", "do: start", "do is only allowed on"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSSMJob(t, ssmStep("command: x, "+tc.field))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestSSMCommandBracesStayLiteral(t *testing.T) {
	const command = "echo {version} ${HOME} {steps.b.c}"
	job, problems := parseSSMJob(t, ssmStep(`command: "echo {version} ${HOME} {steps.b.c}"`))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if job.GroupNeedsVersion("box") {
		t.Error("{version} in command must not make the group need a version")
	}
	step, _ := job.Step("a")
	expanded, err := step.Expand(map[string]string{"version": "1.0.0", "steps.b.c": "filled"})
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	if expanded.Shell != command {
		t.Errorf("Shell after Expand = %q, want %q", expanded.Shell, command)
	}
}

func TestSSMCommandIncludeParamPlain(t *testing.T) {
	const file = includeStepsHeader + "params: [msg]\nsteps:\n" +
		"  - name: build\n    use: ssm-command\n    group: backends\n    command: \"echo ${HOME} {param.msg}\"\n"
	job, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n    with: { msg: hello }\n", map[string]string{"jobs/s.yaml": file})
	if len(problems) > 0 {
		t.Fatalf("include: %v", problems)
	}
	if got, want := job.Steps[0].Shell, "echo ${HOME} hello"; got != want {
		t.Errorf("Shell = %q, want %q", got, want)
	}
}

func TestSSMCommandEnvReadsStepOutput(t *testing.T) {
	const steps = "  - name: build\n    use: run-code\n    group: box\n    image: node:20.11-alpine\n    code: \"true\"\n    outputs: [tag]\n" +
		"  - name: a\n    use: ssm-command\n    group: box\n    command: echo hi\n    env: {TAG: \"{steps.build.tag}\"}\n    needs: [build]\n"
	job, problems := parseSSMJob(t, steps)
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	inv := taggedInventoryForSSM(t)
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Fatalf("a step output in env must be valid, got %v", problems)
	}
}

func TestSSMCommandEnvVersionNeedsVersion(t *testing.T) {
	job, problems := parseSSMJob(t, ssmStep(`command: x, env: {V: "{version}"}`))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if !job.GroupNeedsVersion("box") {
		t.Error("{version} in env must make the group need a version")
	}
	job, problems = parseSSMJob(t, ssmStep(`command: x, env: {V: "1.0.0"}`))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if job.GroupNeedsVersion("box") {
		t.Error("env without {version} must leave the group version-less")
	}
}

func TestSSMCommandNeedsEC2Block(t *testing.T) {
	envs, problems := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	service, problems := ParseService("services/extra.yaml", []byte(extraService))
	if len(problems) > 0 {
		t.Fatalf("service: %v", problems)
	}
	inv, problems := BuildInventory("accounts.yaml", envs, []Service{service})
	if len(problems) > 0 {
		t.Fatalf("inventory: %v", problems)
	}
	onlyExtra := "  box:\n    services: [extra]\n"
	job, problems := ParseJob("jobs/box.yaml", []byte(jobYAML(onlyExtra, "  - {name: a, use: ssm-command, group: box, command: x}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	problems = ValidateJob(job, inv)
	expectProblem(t, problems, `step "a" uses ssm-command, but no service of group "box" has an ec2 block in an environment the job may run in`)
}

// taggedInventoryForSSM is the inventory of the jump service (with an ec2 block)
// in the box group, for validating a job that uses ssm-command.
func taggedInventoryForSSM(t *testing.T) Inventory {
	t.Helper()
	envs, problems := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	service, problems := ParseService("services/jump.yaml", []byte(jumpService))
	if len(problems) > 0 {
		t.Fatalf("service: %v", problems)
	}
	inv, problems := BuildInventory("accounts.yaml", envs, []Service{service})
	if len(problems) > 0 {
		t.Fatalf("inventory: %v", problems)
	}
	return inv
}
