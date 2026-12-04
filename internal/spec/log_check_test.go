package spec

import (
	"strings"
	"testing"
	"time"
)

const logsGroup = "  backends:\n    services: [api]\n"

const logsOnlyService = `apiVersion: yumdrake/v1
kind: Service
name: worker
environments:
  dev-1:
    logs:
      group: /yumdrake/worker
      region: eu-central-1
    vars:
      level: ERROR
      long: "` + "{LONG}" + `"
`

const logsAndECSService = `apiVersion: yumdrake/v1
kind: Service
name: api
environments:
  dev-1:
    ecs_service: arn:aws:ecs:eu-central-1:111111111111:service/c/api
    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/api
    logs:
      group: /yumdrake/api
      region: eu-west-1
    vars:
      level: ERROR
`

func logCheckInventory(t *testing.T) Inventory {
	t.Helper()
	envs, problems := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	var parsed []Service
	for name, text := range map[string]string{
		"api":    apiService,
		"both":   strings.Replace(logsAndECSService, "name: api", "name: both", 1),
		"worker": strings.Replace(logsOnlyService, "{LONG}", strings.Repeat("y", 250), 1),
		"bare":   ecsBareService,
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
	return inv
}

func TestLogCheckParses(t *testing.T) {
	steps := `  - {name: watch, use: log-check, group: backends, pattern: '?ERROR ?panic', max: 5, watch: 5m, when: '{label} == "dev"'}
  - {name: bare, use: log-check, group: backends, pattern: ERROR, watch: 1m}
  - {name: filled, use: log-check, group: backends, pattern: '{{ $.level = "{level}" }}', max: 10000, watch: 1h}
`
	job, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(logsGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	watch, _ := job.Step("watch")
	if watch.Pattern != "?ERROR ?panic" || watch.Max != "5" || watch.Watch != 5*time.Minute || watch.Retry != nil || watch.When == "" {
		t.Errorf("watch = %+v", watch)
	}
	if bare, _ := job.Step("bare"); bare.Max != "" || bare.MaxMatches() != 0 || bare.Watch != time.Minute {
		t.Errorf("bare = %+v", bare)
	}
	if watch.MaxMatches() != 5 {
		t.Errorf("MaxMatches = %d", watch.MaxMatches())
	}
	filled, _ := job.Step("filled")
	if filled.MaxMatches() != 10000 || !filled.UsesPlaceholder("level") {
		t.Errorf("filled = %+v", filled)
	}
	expanded, err := filled.Expand(map[string]string{"level": "ERROR"})
	if err != nil || expanded.Pattern != `{ $.level = "ERROR" }` {
		t.Errorf("expanded = %q, %v", expanded.Pattern, err)
	}
	if job.GroupNeedsVersion("backends") {
		t.Error("log-check needs no version")
	}
}

func TestLogCheckParseRejections(t *testing.T) {
	cases := []struct{ name, step, fragment string }{
		{"no pattern", "{name: a, use: log-check, group: backends, watch: 5m}", `missing required field "pattern"`},
		{"no watch", "{name: a, use: log-check, group: backends, pattern: ERROR}", `missing required field "watch"`},
		{"empty pattern", "{name: a, use: log-check, group: backends, pattern: '', watch: 5m}", "pattern must not be empty"},
		{"pattern too long", "{name: a, use: log-check, group: backends, pattern: " + strings.Repeat("x", 501) + ", watch: 5m}", "pattern is 501 characters, at most 500 are allowed"},
		{"pattern with a newline", "{name: a, use: log-check, group: backends, pattern: \"a\\nb\", watch: 5m}", "pattern must not contain control characters"},
		{"pattern bad placeholder", "{name: a, use: log-check, group: backends, pattern: '{oops', watch: 5m}", "unclosed"},
		{"watch too short", "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 30s}", "watch 30s must be between 1m and 1h"},
		{"watch too long", "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 61m}", "watch 1h1m0s must be between 1m and 1h"},
		{"watch junk", "{name: a, use: log-check, group: backends, pattern: ERROR, watch: soon}", `watch "soon" is not a duration`},
		{"max negative", "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m, max: -1}", "max is -1, must be between 0 and 10000"},
		{"max too big", "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m, max: 10001}", "max is 10001, must be between 0 and 10000"},
		{"max placeholder", "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m, max: \"{n}\"}", "max must be a whole number"},
		{"timeout", "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m, timeout: 10m}", `timeout is not allowed on log-check steps, because watch is its length`},
		{"pattern on verify", "{name: a, use: verify, group: backends, pattern: ERROR}", `pattern is only allowed on log-check steps, but step "a" uses "verify"`},
		{"watch on restart", "{name: a, use: ecs-restart, group: backends, watch: 5m}", `watch is only allowed on log-check steps, but step "a" uses "ecs-restart"`},
		{"max on restart", "{name: a, use: ecs-restart, group: backends, max: 5}", "max is only allowed on asg-action and ecs-scale and log-check steps"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(logsGroup, "  - "+tc.step+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestServiceParsesALogsBlock(t *testing.T) {
	service, problems := ParseService("services/worker.yaml", []byte(strings.Replace(logsOnlyService, "{LONG}", "x", 1)))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	env := service.Environments["dev-1"]
	if !env.HasLogs() || env.Logs.Group != "/yumdrake/worker" || env.Logs.Region != "eu-central-1" || env.Logs.Line == 0 {
		t.Fatalf("logs = %+v", env.Logs)
	}
	if env.HasECS() || (ServiceEnv{}).HasLogs() {
		t.Error("a logs block is not an ECS service, and an empty environment has none")
	}
}

func TestServiceRefusesBadLogsBlocks(t *testing.T) {
	tests := []struct{ name, block, fragment string }{
		{"missing group", "    logs:\n      region: eu-central-1\n", `missing required field "group"`},
		{"missing region", "    logs:\n      group: /a\n", `missing required field "region"`},
		{"bad region", "    logs:\n      group: /a\n      region: mars\n", "logs.region"},
		{"group with a space", "    logs:\n      group: a b\n      region: eu-central-1\n", "logs.group"},
		{"group too long", "    logs:\n      group: " + strings.Repeat("a", 513) + "\n      region: eu-central-1\n", "logs.group"},
		{"unknown key", "    logs:\n      group: /a\n      region: eu-central-1\n      stream: s\n", `unknown field "stream"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseService("services/worker.yaml", []byte("apiVersion: yumdrake/v1\nkind: Service\nname: worker\nenvironments:\n  dev-1:\n"+tc.block))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestLogCheckValidation(t *testing.T) {
	inv := logCheckInventory(t)
	group := func(name string) string { return "  backends:\n    services: [" + name + "]\n" }
	cases := []struct{ name, groups, step, fragment string }{
		{"ecs service only", group("api"), "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m}", ""},
		{"logs block only", group("worker"), "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m}", ""},
		{"both", group("both"), "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m}", ""},
		{"neither anywhere", group("bare"), "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m}",
			`step "a" uses log-check, but no service of group "backends" has a logs block or an ECS service in an environment the job may run in`},
		{"one of two services has neither: that one gets no leg", "  backends:\n    services: [api, bare]\n", "{name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m}", ""},
		{"placeholder fills in", group("worker"), "{name: a, use: log-check, group: backends, pattern: '{level}', watch: 5m}", ""},
		{"placeholder fills to a long pattern", group("worker"), "{name: a, use: log-check, group: backends, pattern: '{long}{long}x', watch: 5m}", "pattern is 501 characters once the placeholders are filled in, at most 500 are allowed"},
		{"placeholder unknown", group("worker"), "{name: a, use: log-check, group: backends, pattern: '{nope}', watch: 5m}", "nope"},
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

// A service with neither a logs block nor an ECS service gets no leg, and a
// when that skips the step leaves the service out as for the other block rules.
func TestLogCheckAppliesOnlyWhereThereIsALogToRead(t *testing.T) {
	step := Step{Use: "log-check"}
	for _, tc := range []struct {
		name string
		env  ServiceEnv
		want bool
	}{
		{"nothing", ServiceEnv{}, false},
		{"ecs", ServiceEnv{ECSService: "arn:aws:ecs:eu-central-1:111111111111:service/c/api"}, true},
		{"logs", ServiceEnv{Logs: &LogsBlock{Group: "g", Region: "eu-central-1"}}, true},
	} {
		if got := step.AppliesTo(tc.env); got != tc.want {
			t.Errorf("%s: AppliesTo = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLogCheckActionRules(t *testing.T) {
	if !contains(Actions, "log-check") {
		t.Error("Actions lacks log-check")
	}
	step := Step{Use: "log-check"}
	if ActionNeedsVersion("log-check") || ActionNeedsECS("log-check") || step.NeedsECS() || step.NeedsVersion() || step.DeploysImage() {
		t.Error("log-check needs no ECS lock, no version and deploys no image")
	}
	if class, err := step.ChangeClass(); err != nil || class != ChangesNoAccount {
		t.Errorf("class = %q, %v", class, err)
	}
	if reason := retryAllowed(step); reason == "" {
		t.Error("log-check must refuse retry")
	}
}

// Whoever starts a run could type a pattern that matches nothing and switch the
// check off, so an input is refused in pattern; vars, built-ins and params stay.
func TestLogCheckPatternRefusesAnInputButTakesOtherPlaceholders(t *testing.T) {
	inputs := "  needle: {type: text}\n"
	step := func(pattern string) string {
		return "  - {name: a, use: log-check, group: backends, pattern: '" + pattern + "', watch: 5m}\n"
	}
	_, problems := ParseJob("jobs/api.yaml", []byte(withInputs(inputs, logsGroup, step("{input.needle}"))))
	expectProblem(t, problems, "pattern cannot use an input: whoever starts the run could switch the check off")
	_, problems = ParseJob("jobs/api.yaml", []byte(withInputs(inputs, logsGroup, step("ERROR {input.needle}"))))
	expectProblem(t, problems, "pattern cannot use an input")
	for _, allowed := range []string{"{level}", "{env}", "{service} {label}", "ERROR"} {
		if _, problems := ParseJob("jobs/api.yaml", []byte(withInputs(inputs, logsGroup, step(allowed)))); len(problems) > 0 {
			t.Errorf("%s refused: %v", allowed, problems)
		}
	}

	// A steps file: a param is allowed, an input is refused at the include.
	file := stepsFileWith("params: [word]\n", "  - {name: w, use: log-check, group: backends, pattern: \"{param.word}\", watch: 1m}\n")
	job, problems, _ := includeInputsRun(t, "  - include: shared/s.yaml\n    as: s\n    with: {word: ERROR}\n", map[string]string{sharedPath: file})
	if len(problems) > 0 || len(job.Steps) != 1 || job.Steps[0].Pattern != "ERROR" {
		t.Errorf("a param: %v %+v", problems, job.Steps)
	}
	file = stepsFileWith("", "  - {name: w, use: log-check, group: backends, pattern: \"{input.reason}\", watch: 1m}\n")
	_, problems, _ = includeInputsRun(t, "  - include: shared/s.yaml\n    as: s\n", map[string]string{sharedPath: file})
	expectProblem(t, problems, "pattern cannot use an input")
}

// retry would give a leg that failed on the count a second window and let it pass.
func TestLogCheckRefusesRetry(t *testing.T) {
	_, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(logsGroup, "  - {name: a, use: log-check, group: backends, pattern: ERROR, watch: 5m, retry: {attempts: 2}}\n")))
	expectProblem(t, problems, "retry is not allowed on log-check steps: repeating them is not known to be safe")
}

// An output of an earlier step is not known when the run is planned, so it
// cannot shape what log-check watches: not the pattern, and not the log group
// (a logs block's group takes only a name).
func TestLogCheckRefusesStepOutputsInItsFields(t *testing.T) {
	step := `  - {name: w, use: log-check, group: site, pattern: 'ERROR {steps.build.bundle}', watch: 5m, needs: [build]}` + "\n"
	_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, buildStep+step)))
	expectProblem(t, problems, "{steps.build.bundle} cannot be used in pattern: the value is not known when the run is planned")

	_, problems = ParseService("services/worker.yaml", []byte("apiVersion: yumdrake/v1\nkind: Service\nname: worker\nenvironments:\n  dev-1:\n    logs:\n      group: '{steps.build.bundle}'\n      region: eu-central-1\n"))
	expectProblem(t, problems, "logs.group")
}
