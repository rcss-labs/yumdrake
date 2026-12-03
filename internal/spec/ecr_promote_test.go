package spec

import (
	"strings"
	"testing"
)

// promoteService has an ECR repository in the environment's own account, and
// its sibling "extra" has none.
const promoteService = `apiVersion: yumdrake/v1
kind: Service
name: api
environments:
  dev-1:
    ecs_service: arn:aws:ecs:eu-central-1:111111111111:service/cluster/api
    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/apps/api
    vars:
      build_account: "222222222222"
`

const promoteGroup = `  backends:
    services: [api]
`

const promoteStep = `  - {name: promote, use: ecr-promote, group: backends, from: "apps/{service}", from_account: "{build_account}", from_region: eu-west-1, tag: stable}
  - {name: deploy, use: ecs-deploy, group: backends, needs: [promote]}
`

func promoteInventory(t *testing.T, extraAccounts string) Inventory {
	t.Helper()
	text := genericAccounts + extraAccounts
	list, problems := ParseAccountList("accounts.yaml", []byte(text))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	service, problems := ParseService("services/api.yaml", []byte(promoteService))
	if len(problems) > 0 {
		t.Fatalf("service: %v", problems)
	}
	inv, problems := BuildInventory("accounts.yaml", list.Environments, []Service{service}, list.ReadOnly...)
	if len(problems) > 0 {
		t.Fatalf("inventory: %v", problems)
	}
	return inv
}

func TestECRPromoteStepParses(t *testing.T) {
	job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, promoteStep)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, ok := job.Step("promote")
	if !ok || step.Use != "ecr-promote" || step.From != "apps/{service}" || step.FromAccount != "{build_account}" || step.FromRegion != "eu-west-1" || step.Tag != "stable" {
		t.Fatalf("step = %+v", step)
	}
	if !step.NeedsVersion() || !ActionNeedsVersion("ecr-promote") {
		t.Error("ecr-promote works on a version")
	}
	if class, err := step.ChangeClass(); err != nil || class != ChangesOwnAccountOnly {
		t.Errorf("change class = %q, %v: the source is only read, the destination is the environment's own account", class, err)
	}
	if step.UsesWorkspace() {
		t.Error("ecr-promote does not use the workspace")
	}
	if !job.GroupNeedsVersion("backends") {
		t.Error("a group with an ecr-promote step needs a version")
	}
	minimal, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, "  - {name: promote, use: ecr-promote, group: backends, from: apps/api}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse minimal: %v", problems)
	}
	if got := minimal.Steps[0]; got.FromAccount != "" || got.FromRegion != "" || got.Tag != "" {
		t.Errorf("optional fields should be empty: %+v", got)
	}
}

func TestECRPromoteParseRejections(t *testing.T) {
	cases := []struct{ name, step, fragment string }{
		{"missing from", "  - {name: p, use: ecr-promote, group: backends}", `missing required field "from"`},
		{"unclosed placeholder", "  - {name: p, use: ecr-promote, group: backends, from: \"apps/{service\"}", "unclosed"},
		{"unquoted account", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_account: 222222222222}", "quoted string"},
		{"short account", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_account: \"2222\"}", "exactly 12 digits"},
		{"run in account", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_account: \"{run}\"}", "cannot depend on {run}"},
		{"bad region", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_region: Europe}", "from_region"},
		{"bad tag", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, tag: \"-x\"}", "tag"},
		{"tag with a space", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, tag: \"a b\"}", "tag"},
		{"bad repository name", "  - {name: p, use: ecr-promote, group: backends, from: \"Apps/API\"}", "from"},
		{"to is not a field of ecr-promote", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, to: x}", "to is only allowed on"},
		{"from_region on s3-action", "  - {name: g, use: s3-action, do: get, group: backends, from: \"s3://b-x/k\", to: d, from_region: eu-west-1}", "from_region is only allowed on ecr-promote"},
		{"tag that is the version", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, tag: \"{version}\"}", "tag cannot use {version}"},
		{"tag that contains the version", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, tag: \"rc-{version}\"}", "tag cannot use {version}"},
		{"tag on ecs-deploy", "  - {name: d, use: ecs-deploy, group: backends, tag: stable}", "tag is only allowed on ecr-promote"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, tc.step+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestECRPromoteValidation(t *testing.T) {
	cases := []struct {
		name, steps, fragment string // fragment "" means valid
		accounts              string
	}{
		{"valid, source in another account", promoteStep, "", "  - aws_account: \"333333333333\"\n    read_only: true\n"},
		{"the account may be read only", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_account: \"333333333333\"}\n", "", "  - aws_account: \"333333333333\"\n    read_only: true\n"},
		{"unknown account", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_account: \"999999999999\"}\n", `from_account "999999999999" is not an account in accounts.yaml`, ""},
		{"account placeholder that fills in to a non account", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_account: \"{service}\"}\n", "not an AWS account id", ""},
		{"unknown placeholder", "  - {name: p, use: ecr-promote, group: backends, from: \"apps/{nope}\"}\n", "{nope}", ""},
		{"repository that fills in to a bad name", "  - {name: p, use: ecr-promote, group: backends, from: \"{service}/X\"}\n", "from", ""},
		{"source is the destination", "  - {name: p, use: ecr-promote, group: backends, from: apps/api}\n", "nothing to promote: the source is the destination", ""},
		{"source is the destination, written with the account and region", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_account: \"111111111111\", from_region: eu-central-1}\n", "nothing to promote: the source is the destination", ""},
		{"same repository with a tag is a tag operation", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, tag: stable}\n", "", ""},
		{"same name in another region is another repository", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_region: eu-west-1}\n", "", ""},
		{"same name in another account is another repository", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_account: \"222222222222\"}\n", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := promoteInventory(t, tc.accounts)
			job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, tc.steps)))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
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

func TestECRPromoteNeedsAnECRRepository(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(siteGroup, "  - {name: p, use: ecr-promote, group: site, from: apps/site}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), `step "p" uses ecr-promote, but service "site" has no ecr_repository in environment "dev-1"`)
}

func TestECRPromoteAccountsAreClassified(t *testing.T) {
	step := Step{Name: "p", Use: "ecr-promote", FromAccount: "222222222222"}
	if got := step.AccountFields(); len(got) != 1 || got["from_account"] != "222222222222" {
		t.Errorf("account fields = %v: the source account must be connected like an s3-action get's", got)
	}
	if got := step.ChangedAccounts(); len(got) != 0 {
		t.Errorf("changed accounts = %v: the source account is only read", got)
	}
	if got := (Step{Name: "p", Use: "ecr-promote"}).AccountFields(); len(got) != 0 {
		t.Errorf("a source in the environment's own account names none: %v", got)
	}
}

func TestECRPromotionsFor(t *testing.T) {
	job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, strings.Join([]string{
		"  - {name: promote, use: ecr-promote, group: backends, from: apps/api, from_account: \"222222222222\"}",
		"  - {name: gate, use: verify, group: backends, url: \"https://x.example\", needs: [promote]}",
		"  - {name: deploy, use: ecs-deploy, group: backends, needs: [gate]}",
		"  - {name: lone, use: ecr-promote, group: backends, from: apps/other, from_account: \"222222222222\"}",
		"  - {name: restart, use: ecs-restart, group: backends, needs: [lone]}",
		"",
	}, "\n"))))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	got := job.PromotionsFor("backends")
	if len(got) != 1 || got[0].Name != "promote" {
		t.Fatalf("promotions = %+v: only a promote that an image-deploying step needs, directly or through others, counts", got)
	}
	if none := job.PromotionsFor("nope"); len(none) != 0 {
		t.Errorf("an unknown group has none: %v", none)
	}
	if !ActionDeploysImage("ecs-deploy") || ActionDeploysImage("ecs-restart") {
		t.Error("ecs-deploy deploys the version's image, ecs-restart does not")
	}
}

// The destination is written with the environment's credentials, so a
// repository in another account is refused: the foreign-account rules would
// never see that write.
func TestECRPromoteRefusesARepositoryInAnotherAccount(t *testing.T) {
	list, problems := ParseAccountList("accounts.yaml", []byte(genericAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	other := strings.Replace(promoteService, "111111111111.dkr.ecr", "222222222222.dkr.ecr", 1)
	service, problems := ParseService("services/api.yaml", []byte(other))
	if len(problems) > 0 {
		t.Fatalf("service: %v", problems)
	}
	inv, problems := BuildInventory("accounts.yaml", list.Environments, []Service{service}, list.ReadOnly...)
	if len(problems) > 0 {
		t.Fatalf("inventory: %v", problems)
	}
	job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, "  - {name: p, use: ecr-promote, group: backends, from: apps/api, from_account: \"333333333333\"}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), "ecr-promote writes to the service's repository, which is in account 222222222222, not the environment's account 111111111111")
}
