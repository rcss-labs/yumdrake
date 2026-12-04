package spec

import (
	"strings"
	"testing"
)

const healthService = `apiVersion: yumdrake/v1
kind: Service
name: site
environments:
  dev-1:
    vars:
      host: site.dev.example.com
    health:
      url: "https://{host}/health"
      expect_status: 204
      expect_text: '"ok"'
  prod-1:
    vars:
      host: site.example.com
`

const healthGroup = "  site:\n    services: [site]\n"

func healthInventory(t *testing.T, services ...string) Inventory {
	t.Helper()
	return genericInventory(t, services...)
}

func TestServiceParsesAHealthBlock(t *testing.T) {
	service, problems := ParseService("services/site.yaml", []byte(healthService))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	dev := service.Environments["dev-1"]
	if !dev.HasHealth() || dev.Health.URL != "https://{host}/health" || dev.Health.ExpectStatus != 204 || dev.Health.ExpectText != `"ok"` || dev.Health.Line == 0 {
		t.Fatalf("health = %+v", dev.Health)
	}
	if service.Environments["prod-1"].HasHealth() || (ServiceEnv{}).HasHealth() {
		t.Error("an environment without the block has no health")
	}
	minimal := string(serviceWithBlockFor("site", "    health:\n      url: \"http://x.example.com/\"\n"))
	service, problems = ParseService("services/site.yaml", []byte(minimal))
	if len(problems) > 0 {
		t.Fatalf("minimal block: %v", problems)
	}
	if h := service.Environments["dev-1"].Health; h.ExpectStatus != 0 || h.ExpectText != "" {
		t.Errorf("optional fields must stay unset: %+v", h)
	}
}

func TestServiceRefusesBadHealthBlocks(t *testing.T) {
	tests := []struct{ name, block, fragment string }{
		{"missing url", "    health:\n      expect_status: 200\n", `missing required field "url"`},
		{"url not http", "    health:\n      url: \"ftp://x\"\n", "http"},
		{"url without a scheme", "    health:\n      url: \"x.example.com/health\"\n", "http"},
		{"bad placeholder text", "    health:\n      url: \"https://{env\"\n", "url"},
		{"status out of range", "    health:\n      url: \"https://x\"\n      expect_status: 99\n", "expect_status"},
		{"empty expect_text", "    health:\n      url: \"https://x\"\n      expect_text: \"\"\n", "expect_text"},
		{"expect_text too long", "    health:\n      url: \"https://x\"\n      expect_text: '" + strings.Repeat("x", 1025) + "'\n", "expect_text is 1025 bytes, at most 1024 are allowed"},
		{"unknown key", "    health:\n      url: \"https://x\"\n      timeout: 5s\n", `unknown field "timeout" in health`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, problems := ParseService("services/site.yaml", serviceWithBlockFor("site", tt.block))
			expectProblem(t, problems, tt.fragment)
		})
	}
}

func TestVerifyHealthStepParses(t *testing.T) {
	job, problems := parseSteps(t, "  - {name: a, use: verify, group: site, health: true, expect_status: 201, expect_text: up, stable_for: 5s, timeout: 1m, retry: {attempts: 2}}\n"+
		"  - {name: b, use: verify, group: site, health: false, url: \"https://x\"}")
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	a, b := job.Steps[0], job.Steps[1]
	if !a.Health || a.URL != "" || a.ExpectStatus != 201 || a.ExpectText != "up" || a.Retry == nil {
		t.Errorf("health step = %+v", a)
	}
	if b.Health || b.URL != "https://x" {
		t.Errorf("health: false is the same as leaving it out: %+v", b)
	}
	if a.NeedsECS() || a.NeedsVersion() {
		t.Error("a health step needs neither an ECS service nor a version")
	}
}

func TestVerifyHealthStepRefusals(t *testing.T) {
	cases := []struct{ name, step, fragment string }{
		{"with url", "{name: a, use: verify, group: site, health: true, url: \"https://x\"}", "a verify step takes health or url, not both"},
		{"not a boolean", "{name: a, use: verify, group: site, health: maybe}", "boolean"},
		{"on another action", "{name: a, use: ecs-restart, group: site, health: true}", "health is only allowed on verify steps"},
		{"false without url still needs url for expect_status", "{name: a, use: verify, group: site, health: false, expect_status: 200}", "expect_status needs url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSteps(t, "  - "+tc.step)
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestHealthStepAppliesOnlyToServicesWithTheBlock(t *testing.T) {
	step := Step{Use: "verify", Health: true}
	if !step.AppliesTo(ServiceEnv{Health: &HealthBlock{URL: "https://x"}}) || step.AppliesTo(ServiceEnv{}) {
		t.Error("a health step follows the health block")
	}
	if step.SelectorKind() != "health" {
		t.Errorf("selector kind = %q", step.SelectorKind())
	}
	if !(Step{Use: "verify"}).AppliesTo(ServiceEnv{}) || (Step{Use: "verify"}).SelectorKind() != "" {
		t.Error("a verify step without health applies to every service, as before")
	}
	runs, err := (Step{Use: "verify", Health: true, When: `{env} == "dev-1"`}).RunsFor(ServiceEnv{}, map[string]string{"env": "dev-1"})
	if err != nil || runs {
		t.Errorf("no block, no leg, whatever when says: %v %v", runs, err)
	}
}

func TestWithHealthStepValueWinsOverTheBlockForEachField(t *testing.T) {
	block := &HealthBlock{URL: "https://{host}/health", ExpectStatus: 204, ExpectText: "block"}
	got := Step{Use: "verify", Health: true}.WithHealth(block)
	if got.URL != block.URL || got.EffectiveExpectStatus() != 204 || got.ExpectText != "block" {
		t.Errorf("block values = %+v", got)
	}
	got = Step{Use: "verify", Health: true, ExpectStatus: 201}.WithHealth(block)
	if got.EffectiveExpectStatus() != 201 || got.ExpectText != "block" {
		t.Errorf("step status must win: %+v", got)
	}
	got = Step{Use: "verify", Health: true, ExpectText: "step"}.WithHealth(block)
	if got.ExpectText != "step" || got.EffectiveExpectStatus() != 204 {
		t.Errorf("step text must win: %+v", got)
	}
	got = Step{Use: "verify", Health: true}.WithHealth(&HealthBlock{URL: "https://x"})
	if got.EffectiveExpectStatus() != 200 {
		t.Errorf("without a status anywhere the default 200 applies: %+v", got)
	}
	if plain := (Step{Use: "verify", URL: "https://own"}).WithHealth(block); plain.URL != "https://own" {
		t.Errorf("a step without health is untouched: %+v", plain)
	}
}

func TestValidateJobHealthSteps(t *testing.T) {
	plain := apiService // has no health block
	inv := healthInventory(t, plain, healthService)
	cases := []struct {
		name, groups, step, fragment string // fragment "" means valid
	}{
		{"group with a block", healthGroup, "{name: v, use: verify, group: site, health: true}", ""},
		{"a service of the group without a block is fine", "  site:\n    services: [site, api]\n", "{name: v, use: verify, group: site, health: true}", ""},
		{"no service has the block", "  api:\n    services: [api]\n", "{name: v, use: verify, group: api, health: true}", `step "v" uses verify with health, but no service of group "api" has a health block in an environment the job may run in`},
		{"step status and text", healthGroup, "{name: v, use: verify, group: site, health: true, expect_status: 200, expect_text: up}", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(tc.groups, "  - "+tc.step+"\n")))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("problems: %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestValidateJobChecksTheBlocksURLLikeAStepURL(t *testing.T) {
	cases := []struct{ name, url, fragment string }{
		{"unknown placeholder", "https://{nope}.example.com/", "{nope}"},
		{"not an address once filled in", "{host}", "is not an http or https address once the placeholders are filled in"},
		{"a var of another service", "https://{bucket}.example.com/", "{bucket}"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service := "apiVersion: yumdrake/v1\nkind: Service\nname: site\nenvironments:\n  dev-1:\n    vars:\n      host: site.dev.example.com\n    health:\n      url: \"" + tc.url + "\"\n"
			inv := healthInventory(t, apiService, service)
			job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(healthGroup, "  - {name: v, use: verify, group: site, health: true}\n")))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			expectProblem(t, ValidateJob(job, inv), tc.fragment)
		})
	}
	// The same URL on a step is refused with the same text.
	inv := healthInventory(t, apiService, siteService)
	job, _ := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, "  - {name: v, use: verify, group: site, url: \"{bucket}\"}\n")))
	expectProblem(t, ValidateJob(job, inv), "is not an http or https address once the placeholders are filled in")
}

func TestHealthStepWithWhenIsValidatedOnlyWhereItRuns(t *testing.T) {
	inv := healthInventory(t, apiService, healthService)
	steps := "  - {name: v, use: verify, group: site, health: true, when: '{env} == \"dev-1\"'}\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(healthGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
}

func TestHealthIsTakenInAStepsFileButNeverFromAParam(t *testing.T) {
	file := includeStepsHeader + "steps:\n  - name: v\n    use: verify\n    group: backends\n    health: true\n"
	if _, problems := ParseSteps("s.yaml", []byte(file)); len(problems) > 0 {
		t.Fatalf("ParseSteps: %v", problems)
	}
	job, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n", map[string]string{"jobs/s.yaml": file})
	if len(problems) > 0 {
		t.Fatalf("include: %v", problems)
	}
	if !stepNamed(t, job, "s-v").Health {
		t.Errorf("steps = %v", job.Steps)
	}

	param := includeStepsHeader + "params: [x]\nsteps:\n  - name: v\n    use: verify\n    group: backends\n    health: \"{param.x}\"\n"
	want := "{param.x} cannot be used in health: whether a step checks the service's health block cannot come from a param"
	_, problems = ParseSteps("s.yaml", []byte(param))
	requireProblem(t, problems, 0, want)
	steps := "  - include: s.yaml\n    as: s\n    with: { x: 'true' }\n"
	_, problems, _ = includeRun(t, steps, map[string]string{"jobs/s.yaml": param})
	requireProblem(t, problems, lineOf(includeJobHeader+steps, "- include:"), `include "s.yaml", step "v": `+want)
}

func TestHealthIsAKnownField(t *testing.T) {
	has := func(kind, want string) bool {
		for _, path := range KnownFields(kind) {
			if path == want {
				return true
			}
		}
		return false
	}
	for kind, paths := range map[string][]string{
		"Service": {"environments.*.health", "environments.*.health.url", "environments.*.health.expect_status", "environments.*.health.expect_text"},
		"Job":     {"steps[].health"},
		"Steps":   {"steps[].health"},
	} {
		for _, path := range paths {
			if !has(kind, path) {
				t.Errorf("KnownFields(%s) lacks %q", kind, path)
			}
		}
	}
}

// The block is inventory, written once for every run: only what the service
// and its environment know may be in its address, never what one run or the
// person starting it supplies.
func TestHealthBlockURLRefusesPlaceholdersOfARun(t *testing.T) {
	for _, name := range []string{"input.x", "version", "run", "steps.build.out", "param.x", "trigger.x"} {
		t.Run(name, func(t *testing.T) {
			block := "    health:\n      url: \"https://{env}.example.com/{" + name + "}/health\"\n"
			_, problems := ParseService("services/site.yaml", serviceWithBlockFor("site", block))
			if len(problems) != 1 || !strings.Contains(problems[0].Message, "{"+name+"}") || !strings.Contains(problems[0].Message, "health block cannot use") {
				t.Fatalf("problems = %v, want one naming {%s} and saying the block cannot use it", problems, name)
			}
		})
	}
}

func TestHealthBlockURLAllowsTheInventoryPlaceholdersAndLiteralBraces(t *testing.T) {
	block := "    vars:\n      host: x\n    health:\n      url: \"https://{host}.{env}.{label}.{service}.{account}.example.com/{{version}}\"\n"
	if _, problems := ParseService("services/site.yaml", serviceWithBlockFor("site", block)); len(problems) > 0 {
		t.Fatalf("problems = %v", problems)
	}
}

// Each service has its own block, so each is checked: a bad address on the
// second service is found although the first one's is fine, and the problem
// names the second.
func TestValidateJobChecksTheBlockOfEveryServiceNotOnlyTheFirst(t *testing.T) {
	second := strings.NewReplacer("name: site", "name: extra", "{host}", "{nope}").Replace(healthService)
	inv := healthInventory(t, apiService, healthService, second)
	groups := "  site:\n    services: [site, extra]\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(groups, "  - {name: v, use: verify, group: site, health: true}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	problems = ValidateJob(job, inv)
	expectProblem(t, problems, `service "extra"`)
	for _, p := range problems {
		if strings.Contains(p.Message, `service "site"`) {
			t.Errorf("the first service's block is fine but got: %v", p)
		}
	}
}

// Inputs elsewhere in the job do not change how a health step is read or checked.
func TestHealthStepWorksInAJobThatDeclaresInputs(t *testing.T) {
	inputs := "  reason:\n    title: Why\n    type: text\n    required: true\n    max_length: 50\n"
	steps := "  - {name: v, use: verify, group: site, health: true}\n  - {name: u, use: verify, group: site, url: \"https://x.example.com/{input.reason}\"}\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(withInputs(inputs, healthGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, healthInventory(t, apiService, healthService)); len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
}

// An output of an earlier step ({steps.x.y}) is a placeholder kind of its own
// (see outputs.go): it is refused in the health block of a service by the block's
// allow-list, and in the fields of a verify step that carry the health address
// (health, url, expect_text) by the outputs refusals.
func TestAnOutputIsRefusedInTheHealthBlockAndInVerifyHealthFields(t *testing.T) {
	_, problems := ParseService("services/site.yaml", serviceWithBlockFor("site", "    health:\n      url: \"https://x.example.com/{steps.build.bundle}\"\n"))
	expectProblem(t, problems, "{steps.build.bundle}")
	expectProblem(t, problems, "the health block cannot use it")

	for _, step := range []string{
		`  - {name: v, use: verify, group: site, health: true, expect_text: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: v, use: verify, group: site, url: "http://x/{steps.build.bundle}", needs: [build]}`,
		`  - {name: v, use: verify, group: site, url: "http://x", expect_text: "{steps.build.bundle}", needs: [build]}`,
		`  - {name: v, use: verify, group: site, health: "{steps.build.bundle}", needs: [build]}`,
	} {
		_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(healthGroup, buildStep+step+"\n")))
		if len(problems) == 0 {
			t.Errorf("%s: accepted", step)
			continue
		}
		expectProblem(t, problems, "{steps.build.bundle}")
	}
}
