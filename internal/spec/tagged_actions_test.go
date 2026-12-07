package spec

import (
	"slices"
	"strings"
	"testing"
)

const jumpService = `apiVersion: yumdrake/v1
kind: Service
name: jump
environments:
  dev-1:
    vars:
      workers_min: "abc"
      workers_max: "4"
      jump_only: "3"
    ec2:
      region: eu-central-1
      tags: { Role: jumphost }
    asg:
      region: eu-central-1
      tags: { Role: workers }
`

const extraService = `apiVersion: yumdrake/v1
kind: Service
name: extra
environments:
  dev-1:
    vars:
      workers_min: "1"
      workers_max: "4"
`

const boxGroup = "  box:\n    services: [jump]\n"

func TestTaggedActionStepsParse(t *testing.T) {
	steps := `  - {name: stop-box, use: ec2-action, do: stop, group: box, timeout: 10m}
  - {name: reboot-box, use: ec2-action, do: reboot, group: box}
  - {name: sleep, use: asg-action, do: stop, group: box}
  - {name: wake, use: asg-action, do: start, group: box, count: 2}
  - {name: roll, use: asg-action, do: refresh, group: box}
  - {name: size, use: asg-action, do: set, group: box, min: 1, max: "{workers_max}", desired: 2}
`
	job, problems := ParseJob("jobs/box.yaml", []byte(jobYAML(boxGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	size, _ := job.Step("size")
	if size.Min != "1" || size.Max != "{workers_max}" || size.Desired != "2" {
		t.Errorf("min/max/desired = %q %q %q", size.Min, size.Max, size.Desired)
	}
	wake, _ := job.Step("wake")
	if wake.Count != 2 || wake.Do != "start" {
		t.Errorf("wake = %+v", wake)
	}
	for use, kind := range map[string]string{"ec2-action": "ec2", "asg-action": "asg", "ecs-restart": "", "s3-action": ""} {
		if got := (Step{Use: use}).SelectorKind(); got != kind {
			t.Errorf("SelectorKind(%s) = %q, want %q", use, got, kind)
		}
	}
	ec2Only := ServiceEnv{EC2: &TagSelector{}}
	if !(Step{Use: "ec2-action"}).AppliesTo(ec2Only) || (Step{Use: "asg-action"}).AppliesTo(ec2Only) || !(Step{Use: "ecs-restart"}).AppliesTo(ec2Only) {
		t.Error("AppliesTo must follow the block of the action and be true for every other action")
	}
}

func TestTaggedActionParseRejections(t *testing.T) {
	cases := []struct{ name, step, fragment string }{
		{"ec2 without do", "{name: a, use: ec2-action, group: box}", `missing required field "do"`},
		{"ec2 do invalid", "{name: a, use: ec2-action, group: box, do: refresh}", `do "refresh" is invalid: must be one of start, stop, reboot`},
		{"asg without do", "{name: a, use: asg-action, group: box}", `missing required field "do"`},
		{"asg do invalid", "{name: a, use: asg-action, group: box, do: reboot}", `do "reboot" is invalid: must be one of start, stop, refresh, set`},
		{"s3 do unchanged", "{name: a, use: s3-action, group: box, do: sync}", "must be one of get, put, delete"},
		{"min on stop", "{name: a, use: asg-action, group: box, do: stop, min: 1}", `min is only allowed with do: set, but step "a" has do: stop`},
		{"count on stop", "{name: a, use: asg-action, group: box, do: stop, count: 1}", `count is only allowed with do: start, but step "a" has do: stop`},
		{"count on ec2", "{name: a, use: ec2-action, group: box, do: start, count: 1}", "count is only allowed on ecs-resume and asg-action steps"},
		{"min on ec2", "{name: a, use: ec2-action, group: box, do: start, min: 1}", `min is only allowed on asg-action and ecs-scale steps, but step "a" uses "ec2-action"`},
		{"set without numbers", "{name: a, use: asg-action, group: box, do: set}", `step "a" has do: set but none of min, max, desired`},
		{"min negative", "{name: a, use: asg-action, group: box, do: set, min: -1}", "min is -1, must be between 0 and 10000"},
		{"desired too big", "{name: a, use: asg-action, group: box, do: set, desired: 10001}", "desired is 10001, must be between 0 and 10000"},
		{"max not a number", "{name: a, use: asg-action, group: box, do: set, max: lots}", "max must be a whole number or a placeholder"},
		{"count zero", "{name: a, use: asg-action, group: box, do: start, count: 0}", "count is 0, must be between 1 and 10000"},
		{"bad placeholder", "{name: a, use: asg-action, group: box, do: set, min: \"{x\"}", "unclosed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/box.yaml", []byte(jobYAML(boxGroup, "  - "+tc.step+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestTaggedActionValidation(t *testing.T) {
	envs, problems := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	var parsed []Service
	for name, text := range map[string]string{"jump": jumpService, "extra": extraService} {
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
	mixed := "  box:\n    services: [jump, extra]\n"
	onlyExtra := "  box:\n    services: [extra]\n"
	cases := []struct {
		name, groups, step, fragment string // fragment "" means valid
	}{
		{"min above max", boxGroup, "{name: a, use: asg-action, do: set, group: box, min: 3, max: 2}", "min 3 is above max 2"},
		{"desired above max", boxGroup, "{name: a, use: asg-action, do: set, group: box, desired: 5, max: 2}", "desired 5 is above max 2"},
		{"min above desired", boxGroup, "{name: a, use: asg-action, do: set, group: box, min: 3, desired: 2}", "min 3 is above desired 2"},
		{"placeholder fills to junk", boxGroup, "{name: a, use: asg-action, do: set, group: box, min: \"{workers_min}\"}", `min "abc" is not a whole number between 0 and 10000 once the placeholders are filled in`},
		{"placeholder fills to a number", mixed, "{name: a, use: asg-action, do: set, group: box, max: \"{workers_max}\"}", ""},
		{"no service has ec2", onlyExtra, "{name: a, use: ec2-action, do: stop, group: box}", `step "a" uses ec2-action, but no service of group "box" has an ec2 block in an environment the job may run in`},
		{"no service has asg", onlyExtra, "{name: a, use: asg-action, do: stop, group: box}", `step "a" uses asg-action, but no service of group "box" has an asg block in an environment the job may run in`},
		// The service without the block has no var jump_only: it has no leg, so it is not evaluated.
		{"a var only the service with the block has", mixed, "{name: a, use: asg-action, do: set, group: box, max: \"{jump_only}\"}", ""},
		{"one service has the block", mixed, "{name: a, use: ec2-action, do: stop, group: box}", ""},
		{"set values in order", boxGroup, "{name: a, use: asg-action, do: set, group: box, min: 1, desired: 2, max: 4}", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/box.yaml", []byte(jobYAML(tc.groups, "  - "+tc.step+"\n")))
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

func TestTaggedActionsNeedNoVersionAndNoECS(t *testing.T) {
	for _, use := range []string{"ec2-action", "asg-action"} {
		if ActionNeedsVersion(use) || ActionNeedsECS(use) || (Step{Use: use}).NeedsECS() {
			t.Errorf("%s needs neither a version nor ECS", use)
		}
		if class, err := (Step{Use: use}).ChangeClass(); err != nil || class != ChangesOwnAccountOnly {
			t.Errorf("%s class = %q, %v", use, class, err)
		}
	}
	if !strings.Contains(strings.Join(Actions, " "), "ec2-action asg-action") {
		t.Errorf("Actions = %v", Actions)
	}
}

const databaseService = `apiVersion: yumdrake/v1
kind: Service
name: orders
environments:
  dev-1:
    rds:
      region: eu-central-1
      tags: { Role: orders-db, Env: dev-1 }
`

func TestTheRDSBlockAndDoValuesParse(t *testing.T) {
	service, problems := ParseService("services/orders.yaml", []byte(databaseService))
	if len(problems) > 0 {
		t.Fatalf("service: %v", problems)
	}
	env := service.Environments["dev-1"]
	if !env.HasRDS() || env.HasEC2() || env.RDS.Region != "eu-central-1" || env.RDS.Tags["Role"] != "orders-db" || env.RDS.Tags["Env"] != "dev-1" {
		t.Fatalf("rds block = %+v", env.RDS)
	}
	if got := env.RDS.LockResource("rds", "dev-1"); !strings.HasPrefix(got, "rds:") {
		t.Errorf("LockResource = %q, want the rds: prefix", got)
	}

	const group = "  databases:\n    services: [orders]\n"
	var steps strings.Builder
	for _, do := range []string{"stop", "start", "reboot", "snapshot"} {
		steps.WriteString("  - {name: " + do + "-db, use: rds-action, do: " + do + ", group: databases}\n")
	}
	job, problems := ParseJob("jobs/db.yaml", []byte(jobYAML(group, steps.String())))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	for _, do := range []string{"stop", "start", "reboot", "snapshot"} {
		step, ok := job.Step(do + "-db")
		if !ok || step.Do != do {
			t.Errorf("step %s-db = %+v", do, step)
		}
	}
	if got := (Step{Use: "rds-action"}).SelectorKind(); got != "rds" {
		t.Errorf("SelectorKind = %q, want rds", got)
	}
	rdsOnly := ServiceEnv{RDS: &TagSelector{}}
	if !(Step{Use: "rds-action"}).AppliesTo(rdsOnly) || (Step{Use: "ec2-action"}).AppliesTo(rdsOnly) || (Step{Use: "rds-action"}).AppliesTo(ServiceEnv{EC2: &TagSelector{}}) {
		t.Error("an rds-action step applies only to an environment with an rds block")
	}
	if ActionNeedsVersion("rds-action") || !slices.Contains(Actions, "rds-action") {
		t.Error("rds-action is a listed action that needs no version")
	}
}

func TestTheRDSBlockAndDoRejections(t *testing.T) {
	const group = "  databases:\n    services: [orders]\n"
	stepCases := []struct{ name, step, fragment string }{
		{"without do", "{name: a, use: rds-action, group: databases}", `missing required field "do"`},
		{"bad do", "{name: a, use: rds-action, group: databases, do: refresh}", `do "refresh" is invalid: must be one of stop, start, reboot, snapshot`},
		{"do on another action", "{name: a, use: ecs-restart, group: databases, do: stop}", "do is only allowed on"},
	}
	for _, tc := range stepCases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/db.yaml", []byte(jobYAML(group, "  - "+tc.step+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
	blockCases := []struct{ name, block, fragment string }{
		{"bus is refused", "    rds:\n      region: eu-central-1\n      bus: default\n      tags: { Role: x }\n", "bus"},
		{"no tags", "    rds:\n      region: eu-central-1\n", `missing required field "tags"`},
		{"no region", "    rds:\n      tags: { Role: x }\n", `missing required field "region"`},
		{"unknown field", "    rds:\n      region: eu-central-1\n      tags: { Role: x }\n      engine: aurora\n", "engine"},
	}
	for _, tc := range blockCases {
		t.Run(tc.name, func(t *testing.T) {
			text := "apiVersion: yumdrake/v1\nkind: Service\nname: orders\nenvironments:\n  dev-1:\n" + tc.block
			_, problems := ParseService("services/orders.yaml", []byte(text))
			expectProblem(t, problems, tc.fragment)
		})
	}
}
