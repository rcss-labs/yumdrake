package spec

import (
	"reflect"
	"strings"
	"testing"
)

const cronService = `apiVersion: yumdrake/v1
kind: Service
name: cron
environments:
  dev-1:
    events:
      region: eu-central-1
      tags: { Role: nightly-jobs }
`

func TestServiceParsesEventsBlock(t *testing.T) {
	service, problems := ParseService("services/cron.yaml", serviceWithBlock(`    events:
      region: eu-central-1
      tags: { Role: nightly-jobs, Env: dev-02 }
`))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	env := service.Environments["dev-02"]
	if !env.HasEvents() || env.Events.Region != "eu-central-1" || env.Events.Line == 0 ||
		!reflect.DeepEqual(env.Events.Tags, map[string]string{"Role": "nightly-jobs", "Env": "dev-02"}) {
		t.Fatalf("events = %+v", env.Events)
	}
	if env.Events.BusName() != "default" {
		t.Errorf("bus without a bus field = %q, want default", env.Events.BusName())
	}
	if (ServiceEnv{}).HasEvents() {
		t.Error("an empty environment has no events block")
	}

	service, problems = ParseService("services/cron.yaml", serviceWithBlock(`    events:
      region: eu-central-1
      tags: { Role: nightly-jobs }
      bus: custom-bus
`))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if got := service.Environments["dev-02"].Events.BusName(); got != "custom-bus" {
		t.Errorf("bus = %q", got)
	}
}

func TestServiceRefusesBadEventsBlock(t *testing.T) {
	tests := []struct{ name, block, fragment string }{
		{"missing region", "    events:\n      tags: { A: b }\n", `missing required field "region"`},
		{"bad region", "    events:\n      region: Europe\n      tags: { A: b }\n", `events.region "Europe" is invalid`},
		{"no tags", "    events:\n      region: eu-central-1\n", `missing required field "tags"`},
		{"aws prefix", "    events:\n      region: eu-central-1\n      tags: { \"aws:foo\": v }\n", `events tag key "aws:foo" must not start with aws:`},
		{"bus with a space", "    events:\n      region: eu-central-1\n      tags: { A: b }\n      bus: my bus\n", `events.bus "my bus" is invalid`},
		{"bus is an arn", "    events:\n      region: eu-central-1\n      tags: { A: b }\n      bus: arn:aws:events:eu-central-1:111111111111:event-bus/x\n", "events.bus"},
		{"bus too long", "    events:\n      region: eu-central-1\n      tags: { A: b }\n      bus: " + strings.Repeat("b", 257) + "\n", "events.bus"},
		{"unknown key", "    events:\n      region: eu-central-1\n      tags: { A: b }\n      zone: a\n", `unknown field "zone" in events`},
		{"bus on ec2", "    ec2:\n      region: eu-central-1\n      tags: { A: b }\n      bus: x\n", `unknown field "bus" in ec2`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, problems := ParseService("services/cron.yaml", serviceWithBlock(tt.block))
			for _, problem := range problems {
				if strings.Contains(problem.Message, tt.fragment) {
					return
				}
			}
			t.Errorf("no problem mentions %q: %v", tt.fragment, problems)
		})
	}
}

func TestEventsBlockAcceptsAPartnerBusName(t *testing.T) {
	const bus = "aws.partner/example.com/1234/my-bus"
	service, problems := ParseService("services/cron.yaml", serviceWithBlock("    events:\n      region: eu-central-1\n      tags: { A: b }\n      bus: "+bus+"\n"))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	selector := service.Environments["dev-02"].Events
	if selector.BusName() != bus {
		t.Errorf("bus = %q", selector.BusName())
	}
	if got := selector.LockResource("events", "1"); got != "events:1:eu-central-1:"+bus+":A=b" {
		t.Errorf("lock = %q", got)
	}
}

func TestEventsLockResourceNamesTheBus(t *testing.T) {
	onDefault := TagSelector{Region: "eu-west-1", Tags: map[string]string{"a": "1"}}
	explicitDefault := TagSelector{Region: "eu-west-1", Tags: map[string]string{"a": "1"}, Bus: "default"}
	custom := TagSelector{Region: "eu-west-1", Tags: map[string]string{"a": "1"}, Bus: "custom-bus"}
	if onDefault.LockResource("events", "1") != explicitDefault.LockResource("events", "1") {
		t.Error("an absent bus and bus: default are the same resource")
	}
	if onDefault.LockResource("events", "1") == custom.LockResource("events", "1") {
		t.Error("the same tags on another bus are another resource")
	}
	if got := onDefault.LockResource("ec2", "1"); got != "ec2:1:eu-west-1:a=1" {
		t.Errorf("ec2 lock changed: %q", got)
	}
}

func TestEventsRuleStepParsesAndRefuses(t *testing.T) {
	steps := `  - {name: stop-cron, use: events-rule, do: disable, group: box}
  - {name: start-cron, use: events-rule, do: enable, group: box, needs: [stop-cron]}
`
	job, problems := ParseJob("jobs/box.yaml", []byte(jobYAML(boxGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	stop, _ := job.Step("stop-cron")
	if stop.Do != "disable" || stop.SelectorKind() != "events" {
		t.Errorf("stop = %+v kind %q", stop, stop.SelectorKind())
	}
	if !(Step{Use: "events-rule"}).AppliesTo(ServiceEnv{Events: &TagSelector{}}) || (Step{Use: "events-rule"}).AppliesTo(ServiceEnv{EC2: &TagSelector{}}) {
		t.Error("events-rule applies exactly to services with an events block")
	}
	if (Step{Use: "ec2-action"}).AppliesTo(ServiceEnv{Events: &TagSelector{}}) {
		t.Error("ec2-action must not apply to a service with only an events block")
	}

	cases := []struct{ name, step, fragment string }{
		{"without do", "{name: a, use: events-rule, group: box}", `missing required field "do"`},
		{"do invalid", "{name: a, use: events-rule, group: box, do: stop}", `do "stop" is invalid: must be one of disable, enable`},
		{"count", "{name: a, use: events-rule, group: box, do: enable, count: 1}", "count is only allowed on ecs-resume and asg-action steps"},
		{"min", "{name: a, use: events-rule, group: box, do: enable, min: 1}", `min is only allowed on asg-action and ecs-scale steps, but step "a" uses "events-rule"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/box.yaml", []byte(jobYAML(boxGroup, "  - "+tc.step+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestEventsRuleValidation(t *testing.T) {
	envs, problems := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	var parsed []Service
	for name, text := range map[string]string{"cron": cronService, "extra": extraService} {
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
	cases := []struct{ name, groups, fragment string }{
		{"no service has events", "  box:\n    services: [extra]\n", `step "a" uses events-rule, but no service of group "box" has an events block in an environment the job may run in`},
		{"one service has events", "  box:\n    services: [cron, extra]\n", ""},
		{"all have events", "  box:\n    services: [cron]\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/box.yaml", []byte(jobYAML(tc.groups, "  - {name: a, use: events-rule, do: disable, group: box}\n")))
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

func TestEventsRuleNeedsNoVersionAndNoECS(t *testing.T) {
	if ActionNeedsVersion("events-rule") || ActionNeedsECS("events-rule") || (Step{Use: "events-rule"}).NeedsECS() {
		t.Error("events-rule needs neither a version nor ECS")
	}
	if class, err := (Step{Use: "events-rule"}).ChangeClass(); err != nil || class != ChangesOwnAccountOnly {
		t.Errorf("class = %q, %v", class, err)
	}
	if !contains(Actions, "events-rule") {
		t.Errorf("Actions = %v", Actions)
	}
}

func TestEventsRuleAcceptsWhenAndRunsOnlyWhereItHolds(t *testing.T) {
	steps := "  - {name: stop-cron, use: events-rule, do: disable, group: box, when: '{label} == \"prod\"'}\n"
	job, problems := ParseJob("jobs/box.yaml", []byte(jobYAML(boxGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, _ := job.Step("stop-cron")
	withBlock, without := ServiceEnv{Events: &TagSelector{}}, ServiceEnv{}
	cases := []struct {
		env    ServiceEnv
		label  string
		wanted bool
	}{
		{withBlock, "prod", true},
		{withBlock, "dev", false},
		{without, "prod", false},
	}
	for _, tc := range cases {
		got, err := step.RunsFor(tc.env, map[string]string{"label": tc.label})
		if err != nil || got != tc.wanted {
			t.Errorf("label %q, events block %v: RunsFor = %v, %v; want %v", tc.label, tc.env.HasEvents(), got, err, tc.wanted)
		}
	}
}
