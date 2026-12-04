package spec

import (
	"strings"
	"testing"
)

const triggerGroups = `  backends:
    services: [api]
  site:
    services: [site]
`

const triggerSteps = `  - {name: deploy, use: ecs-deploy, group: backends}
  - {name: restart, use: ecs-restart, group: backends}
`

const designTriggers = `triggers:
  - name: new-backend
    on: new-version
    group: backends
    match: '^1\.\d+\.\d+$'
    environment: dev-1
  - name: from-pipeline
    on: webhook
    environment: dev-1
    secret: pipeline_hook_key
`

// withTriggers puts a triggers block into a job file that has the inputs block of withInputs.
func withTriggers(block, inputs string) string {
	text := jobYAML(triggerGroups, triggerSteps)
	if inputs != "" {
		text = strings.Replace(text, "groups:\n", "inputs:\n"+inputs+"groups:\n", 1)
	}
	return strings.Replace(text, "steps:\n", block+"steps:\n", 1)
}

func parseTriggers(t *testing.T, block, inputs string) (Job, Problems) {
	t.Helper()
	return ParseJob("jobs/frontend.yaml", []byte(withTriggers(block, inputs)))
}

func TestTriggersParseTheDesignExample(t *testing.T) {
	job, problems := parseTriggers(t, designTriggers, "")
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if len(job.Triggers) != 2 {
		t.Fatalf("triggers = %+v", job.Triggers)
	}
	nv, wh := job.Triggers[0], job.Triggers[1]
	if nv.Name != "new-backend" || nv.On != TriggerNewVersion || nv.Group != "backends" || nv.Match != `^1\.\d+\.\d+$` || nv.Environment != "dev-1" {
		t.Errorf("new-version = %+v", nv)
	}
	if wh.Name != "from-pipeline" || wh.On != TriggerWebhook || wh.Secret != "pipeline_hook_key" || wh.Environment != "dev-1" || wh.AllowApproval {
		t.Errorf("webhook = %+v", wh)
	}
	if problems := ValidateJob(job, genericInventory(t, apiService, siteService)); len(problems) > 0 {
		t.Fatalf("validate: %v", problems)
	}
}

func TestAJobWithoutTriggersHasAnEmptyList(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(triggerGroups, triggerSteps)))
	if len(problems) > 0 || job.Triggers == nil || len(job.Triggers) != 0 {
		t.Fatalf("triggers = %#v, problems = %v", job.Triggers, problems)
	}
}

func TestTriggerParseRejections(t *testing.T) {
	six := "triggers:\n"
	for i := 0; i < 6; i++ {
		six += "  - {name: t" + strings.Repeat("a", i) + ", on: webhook, environment: dev-1, secret: k}\n"
	}
	cases := []struct{ name, block, fragment string }{
		{"six triggers", six, "triggers has 6 entries, at most 5 are allowed"},
		{"duplicate name", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k}\n  - {name: a, on: webhook, environment: dev-1, secret: k}\n", `trigger name "a" is used twice`},
		{"no name", "triggers:\n  - {on: webhook, environment: dev-1, secret: k}\n", `missing required field "name"`},
		{"bad name", "triggers:\n  - {name: Bad Name, on: webhook, environment: dev-1, secret: k}\n", "trigger name"},
		{"unknown kind", "triggers:\n  - {name: a, on: push, environment: dev-1}\n", `trigger "a": on "push" is invalid: must be one of new-version, webhook`},
		{"no kind", "triggers:\n  - {name: a, environment: dev-1}\n", `missing required field "on"`},
		{"no environment", "triggers:\n  - {name: a, on: webhook, secret: k}\n", `missing required field "environment"`},
		{"unknown field", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k, colour: red}\n", `unknown field "colour"`},
		{"webhook without secret", "triggers:\n  - {name: a, on: webhook, environment: dev-1}\n", `trigger "a": a webhook trigger needs a secret`},
		{"webhook with group", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k, group: backends}\n", `trigger "a": group takes a new-version trigger`},
		{"webhook with match", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k, match: x}\n", `trigger "a": match takes a new-version trigger`},
		{"new-version with secret", "triggers:\n  - {name: a, on: new-version, environment: dev-1, group: backends, secret: k}\n", `trigger "a": secret takes a webhook trigger`},
		{"new-version without group", "triggers:\n  - {name: a, on: new-version, environment: dev-1}\n", `trigger "a": a new-version trigger needs a group`},
		{"bad secret name", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: Bad-Key}\n", `trigger "a": secret "Bad-Key" is not a secret name`},
		{"bad regular expression", "triggers:\n  - {name: a, on: new-version, environment: dev-1, group: backends, match: '[a-'}\n", `trigger "a": match is not a valid regular expression`},
		{"allow_approval is text", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k, allow_approval: \"yes\"}\n", "allow_approval must be a boolean"},
		{"inputs is a list", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k, inputs: [a]}\n", `trigger "a" inputs must be a mapping`},
		{"an input that is a list", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k, inputs: {x: [1]}}\n", `trigger "a": input "x" must be a single value`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseTriggers(t, tc.block, "")
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestTriggerValidationAgainstTheJobAndInventory(t *testing.T) {
	inputs := "  workers:\n    type: integer\n    min: 1\n    max: 10\n    default: 2\n"
	cases := []struct{ name, block, inputs, fragment string }{
		{"valid, with inputs", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k, inputs: {workers: 5}}\n", inputs, ""},
		{"environment the inventory lacks", "triggers:\n  - {name: a, on: webhook, environment: dev-9, secret: k}\n", "", `trigger "a": environment "dev-9" is not an environment of this job`},
		{"environment whose label the job does not offer", "triggers:\n  - {name: a, on: webhook, environment: stage-1, secret: k}\n", "", `environment "stage-1" is not an environment of this job`},
		{"group that does not exist", "triggers:\n  - {name: a, on: new-version, environment: dev-1, group: nope}\n", "", `trigger "a": group "nope" is not a group of this job`},
		{"group that needs no version", "triggers:\n  - {name: a, on: new-version, environment: dev-1, group: site}\n", "", `trigger "a": group "site" needs no version`},
		{"input out of range", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k, inputs: {workers: 50}}\n", inputs, `trigger "a": input "workers" is 50, must be between 1 and 10`},
		{"input the job does not declare", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k, inputs: {nope: 1}}\n", inputs, `trigger "a": input "nope" is not an input of this job`},
		{"a required input left out", "triggers:\n  - {name: a, on: webhook, environment: dev-1, secret: k}\n", "  why:\n    type: text\n    required: true\n", `trigger "a": input "why" is required`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := withTriggers(tc.block, tc.inputs)
			text = strings.Replace(text, "  labels: [dev, prod]", "  labels: [dev, prod]", 1)
			job, problems := ParseJob("jobs/frontend.yaml", []byte(text))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, triggerInventory(t))
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want valid, got:\n%s", problemsText(problems))
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

// triggerInventory has dev-1 and prod-1 (labels the job offers) and stage-1 (a label it does not).
func triggerInventory(t *testing.T) Inventory {
	t.Helper()
	inv := genericInventory(t, apiService, siteService)
	inv.Environments = append(inv.Environments, Environment{Name: "stage-1", Label: "stage", AWSAccount: "222222222222"})
	return inv
}

func TestTriggersAreRefusedInAnApprovalEnvironmentUnlessAllowed(t *testing.T) {
	approval := "approval:\n  when:\n    labels: [prod]\n"
	build := func(extra string) Job {
		text := withTriggers("triggers:\n  - {name: a, on: webhook, environment: prod-1, secret: k"+extra+"}\n", "")
		text = strings.Replace(text, "groups:\n", approval+"groups:\n", 1)
		job, problems := ParseJob("jobs/frontend.yaml", []byte(text))
		if len(problems) > 0 {
			t.Fatalf("parse: %v", problems)
		}
		return job
	}
	expectProblem(t, ValidateJob(build(""), triggerInventory(t)),
		`trigger "a": prod-1 needs approval, so a trigger there would create approval requests; write allow_approval: true if that is meant`)
	if problems := ValidateJob(build(", allow_approval: true"), triggerInventory(t)); len(problems) > 0 {
		t.Fatalf("allow_approval: %v", problems)
	}
}

func TestTriggerDefinitionChangesWithEverythingButTheName(t *testing.T) {
	base := func(mutate func(*Job)) string {
		job, problems := parseTriggers(t, designTriggers, "")
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		if mutate != nil {
			mutate(&job)
		}
		return job.Triggers[0].Definition(job)
	}
	original := base(nil)
	if original == "" || base(nil) != original {
		t.Fatalf("a definition must be stable and not empty, got %q", original)
	}
	if got := base(func(j *Job) { j.Triggers[0].Name = "renamed" }); got != original {
		t.Error("the name is not part of the definition")
	}
	if got := base(func(j *Job) { j.Triggers[0].Line = 99 }); got != original {
		t.Error("the line is not part of the definition")
	}
	changes := map[string]func(*Job){
		"environment":               func(j *Job) { j.Triggers[0].Environment = "prod-1" },
		"match":                     func(j *Job) { j.Triggers[0].Match = "^2" },
		"group":                     func(j *Job) { j.Triggers[0].Group = "site" },
		"inputs":                    func(j *Job) { j.Triggers[0].Inputs = map[string]string{"a": "b"} },
		"approval":                  func(j *Job) { j.Triggers[0].AllowApproval = true },
		"the services of the group": func(j *Job) { j.Groups[0].Services = append(j.Groups[0].Services, "site") },
		"a renamed group":           func(j *Job) { j.Groups[0].ID = "services"; j.Triggers[0].Group = "services" },
	}
	for name, mutate := range changes {
		if got := base(mutate); got == original {
			t.Errorf("changing %s must change the definition", name)
		}
	}
}

func TestTriggerKnownFields(t *testing.T) {
	fields := map[string]bool{}
	for _, path := range KnownFields("Job") {
		fields[path] = true
	}
	for _, want := range []string{"triggers[].name", "triggers[].on", "triggers[].group", "triggers[].match",
		"triggers[].environment", "triggers[].secret", "triggers[].allow_approval", "triggers[].inputs", "triggers[].inputs.*"} {
		if !fields[want] {
			t.Errorf("KnownFields(Job) lacks %s", want)
		}
	}
}
