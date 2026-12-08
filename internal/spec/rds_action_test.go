package spec

import (
	"testing"
)

const rdsService = `apiVersion: yumdrake/v1
kind: Service
name: orders
environments:
  dev-1:
    rds:
      region: eu-central-1
      tags: { Role: orders-db }
`

const rdsReportsService = `apiVersion: yumdrake/v1
kind: Service
name: reports
environments:
  dev-1:
    rds:
      region: eu-central-1
      tags: { Role: reports-db }
`

// rdsInventory builds the inventory of the generic accounts with the services
// "orders" and "reports", which have an rds block in dev-1, and "extra", which has none.
func rdsInventory(t *testing.T) Inventory {
	t.Helper()
	envs, problems := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	var parsed []Service
	for name, text := range map[string]string{"orders": rdsService, "reports": rdsReportsService, "extra": extraService} {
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

func TestRDSActionWithoutRDSBlockIsAJobProblem(t *testing.T) {
	inv := rdsInventory(t)
	job, problems := ParseJob("jobs/g.yaml", []byte(jobYAML("  g:\n    services: [extra]\n", "  - {name: x, use: rds-action, group: g, do: stop}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), `step "x" uses rds-action, but no service of group "g" has an rds block in an environment the job may run in`)
}

func TestRDSActionRunsOnlyForServicesWithTheBlock(t *testing.T) {
	inv := rdsInventory(t)
	job, problems := ParseJob("jobs/g.yaml", []byte(jobYAML("  g:\n    services: [orders, extra]\n", "  - {name: x, use: rds-action, group: g, do: stop}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Fatalf("want valid, got %v", problems)
	}
	step, _ := job.Step("x")
	withBlock, without := ServiceEnv{RDS: &TagSelector{}}, ServiceEnv{}
	if !step.AppliesTo(withBlock) || step.AppliesTo(without) {
		t.Errorf("AppliesTo: with block %v, without %v", step.AppliesTo(withBlock), step.AppliesTo(without))
	}
	if got, err := step.RunsFor(withBlock, map[string]string{}); err != nil || !got {
		t.Errorf("with block: RunsFor = %v, %v; want true", got, err)
	}
	if got, err := step.RunsFor(without, map[string]string{}); err != nil || got {
		t.Errorf("without block: RunsFor = %v, %v; want false", got, err)
	}
}

func TestRDSActionTimeoutIsLimitedToSixHours(t *testing.T) {
	steps := func(timeout string) string {
		return "  - {name: snap, use: rds-action, group: g, do: snapshot, timeout: " + timeout + "}\n"
	}
	if _, problems := ParseJob("jobs/g.yaml", []byte(jobYAML("  g:\n    services: [orders]\n", steps("6h")))); len(problems) > 0 {
		t.Errorf("6h should be accepted: %v", problems)
	}
	_, problems := ParseJob("jobs/g.yaml", []byte(jobYAML("  g:\n    services: [orders]\n", steps("7h"))))
	expectProblem(t, problems, "timeout 7h0m0s is more than 6h on an rds-action step")
}

func TestRDSActionRetryIsRefusedAndAllowFailureIsAccepted(t *testing.T) {
	retry := "  - {name: x, use: rds-action, group: g, do: stop, retry: {attempts: 2}}\n"
	_, problems := ParseJob("jobs/g.yaml", []byte(jobYAML("  g:\n    services: [orders]\n", retry)))
	expectProblem(t, problems, "retry is not allowed on rds-action steps: repeating them is not known to be safe")

	allow := "  - {name: x, use: rds-action, group: g, do: stop, allow_failure: true}\n"
	if _, problems := ParseJob("jobs/g.yaml", []byte(jobYAML("  g:\n    services: [orders]\n", allow))); len(problems) > 0 {
		t.Errorf("allow_failure should be accepted: %v", problems)
	}
}

const oneGroupOfDatabases = "  g:\n    services: [orders]\n"

func TestSecondSnapshotOfAGroupIsRefused(t *testing.T) {
	inv := rdsInventory(t)
	steps := "  - {name: a, use: rds-action, group: g, do: snapshot}\n  - {name: b, use: rds-action, group: g, do: snapshot}\n"
	job, problems := ParseJob("jobs/g.yaml", []byte(jobYAML(oneGroupOfDatabases, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	problems = ValidateJob(job, inv)
	expectProblem(t, problems, `step "b" also takes a snapshot of group "g": a job takes one snapshot per group`)
	if _, ok := problemMentioning(problems, `step "a" also takes`); ok {
		t.Errorf("the first snapshot must not be named: %v", problems)
	}
}

func TestSnapshotsOfDifferentGroupsAreAllowed(t *testing.T) {
	inv := rdsInventory(t)
	groups := oneGroupOfDatabases + "  h:\n    services: [reports]\n"
	steps := "  - {name: a, use: rds-action, group: g, do: snapshot}\n  - {name: b, use: rds-action, group: h, do: snapshot}\n"
	job, problems := ParseJob("jobs/g.yaml", []byte(jobYAML(groups, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Errorf("want valid, got %v", problems)
	}
}

func TestSnapshotInAlwaysCountsWithTheSteps(t *testing.T) {
	inv := rdsInventory(t)
	text := jobYAML(oneGroupOfDatabases, "  - {name: a, use: rds-action, group: g, do: snapshot}\n") +
		"always:\n  steps:\n    - {name: b, use: rds-action, group: g, do: snapshot}\n"
	job, problems := ParseJob("jobs/g.yaml", []byte(text))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), `step "b" also takes a snapshot of group "g": a job takes one snapshot per group`)
}

func TestSnapshotFromAnIncludedStepsFileCounts(t *testing.T) {
	inv := rdsInventory(t)
	steps := "  - {name: a, use: rds-action, group: g, do: snapshot}\n  - include: shared/snap.yaml\n    as: s\n"
	files := map[string]string{"jobs/shared/snap.yaml": includeStepsHeader + "steps:\n  - name: b\n    use: rds-action\n    group: g\n    do: snapshot\n"}
	resolve := func(path string) ([]byte, error) {
		text, ok := files[path]
		if !ok {
			return nil, ErrIncludeNotFound
		}
		return []byte(text), nil
	}
	job, problems := ParseJobWith("jobs/g.yaml", []byte(jobYAML(oneGroupOfDatabases, steps)), resolve)
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), `also takes a snapshot of group "g": a job takes one snapshot per group`)
}

func TestStopAndSnapshotOfOneGroupAreAllowed(t *testing.T) {
	inv := rdsInventory(t)
	steps := "  - {name: stop, use: rds-action, group: g, do: stop}\n  - {name: snap, use: rds-action, group: g, do: snapshot}\n"
	job, problems := ParseJob("jobs/g.yaml", []byte(jobYAML(oneGroupOfDatabases, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Errorf("want valid, got %v", problems)
	}
}

func TestRDSActionEveryDoAllowedInFailureSuccessAndAlwaysBlocks(t *testing.T) {
	for _, block := range []string{"on_failure", "on_success", "always"} {
		for _, do := range []string{"stop", "start", "reboot", "snapshot"} {
			t.Run(block+"/"+do, func(t *testing.T) {
				text := blockedJob(block + ":\n  steps:\n    - {name: x, use: rds-action, group: site, do: " + do + "}\n")
				if _, problems := ParseJob("jobs/frontend.yaml", []byte(text)); len(problems) > 0 {
					t.Errorf("rds-action do %s in %s: problems %v", do, block, problems)
				}
			})
		}
	}
}

func TestRDSActionDoPlaceholderIsRefused(t *testing.T) {
	_, problems := ParseJob("jobs/g.yaml", []byte(jobYAML(oneGroupOfDatabases, "  - {name: x, use: rds-action, group: g, do: \"{vars.x}\"}\n")))
	expectProblem(t, problems, `do "{vars.x}" is invalid: must be one of stop, start, reboot, snapshot`)
}
