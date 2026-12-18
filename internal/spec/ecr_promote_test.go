package spec

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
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
		{"source is the destination, but to_regions copies it into more regions", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, to_regions: [us-east-1]}\n", "", ""},
		{"source is the destination, and to_regions only names the destination's own region", "  - {name: p, use: ecr-promote, group: backends, from: apps/api, to_regions: [eu-central-1]}\n", "nothing to promote: the source is the destination", ""},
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
	got := job.PromotionsFor("backends", always)
	if len(got) != 1 || got[0].Name != "promote" {
		t.Fatalf("promotions = %+v: only a promote that an image-deploying step needs, directly or through others, counts", got)
	}
	if none := job.PromotionsFor("nope", always); len(none) != 0 {
		t.Errorf("an unknown group has none: %v", none)
	}
}

func TestEcrPromoteReadsToRegionsSorted(t *testing.T) {
	job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup,
		"  - {name: promote, use: ecr-promote, group: backends, from: apps/api, to_regions: [us-east-1, eu-west-1]}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, _ := job.Step("promote")
	if got := strings.Join(step.ToRegions, ","); got != "eu-west-1,us-east-1" {
		t.Errorf("to_regions = %q, want the regions sorted", got)
	}
}

func TestEcrPromoteRefusesBadToRegions(t *testing.T) {
	eleven := make([]string, 11)
	for i := range eleven {
		eleven[i] = fmt.Sprintf("a%c-east-1", rune('a'+i))
	}
	cases := []struct{ name, value, fragment string }{
		{"placeholder", `["{region}"]`, "to_regions cannot use placeholders"},
		{"bad region", `[Europe]`, `to_regions "Europe" is invalid: expected a region such as eu-central-1`},
		{"duplicate", `[eu-west-1, eu-west-1]`, "to_regions lists eu-west-1 twice"},
		{"empty list", `[]`, "to_regions needs at least one region"},
		{"11 entries", "[" + strings.Join(eleven, ", ") + "]", "to_regions lists 11 regions, at most 10 are allowed"},
		{"a string instead of a list", "eu-west-1", "to_regions must be a list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := "  - {name: p, use: ecr-promote, group: backends, from: apps/api, to_regions: " + tc.value + "}\n"
			_, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, step)))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestEcrPromoteReadsAScanGate(t *testing.T) {
	job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, strings.Join([]string{
		"  - {name: fast, use: ecr-promote, group: backends, from: apps/api, scan: {fail_on: high}}",
		"  - {name: full, use: ecr-promote, group: backends, from: apps/api, scan: {fail_on: critical, approve_on: high, approve: {groups: [security], users: [pavel@example.com]}, required: 2, wait: 5m, allow_unscanned: true}}",
		"  - {name: approved, use: ecr-promote, group: backends, from: apps/api, scan: {fail_on: critical, approve_on: high, approve: {groups: [security]}}}",
		"",
	}, "\n"))))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	fast, _ := job.Step("fast")
	if fast.Scan == nil || fast.Scan.FailOn != "high" || fast.Scan.Wait != DefaultScanWait || fast.Scan.Approve != nil || fast.Scan.AllowUnscanned {
		t.Errorf("fail_on only: scan = %+v, want the default wait and no approvers", fast.Scan)
	}
	full, _ := job.Step("full")
	want := ScanGate{FailOn: "critical", ApproveOn: "high", Wait: 5 * time.Minute, AllowUnscanned: true, Required: 2,
		Approve: &Approvers{Groups: []string{"security"}, Users: []string{"pavel@example.com"}}}
	if full.Scan != nil && full.Scan.Approve != nil {
		full.Scan.Approve.Line = 0
	}
	if full.Scan == nil || !reflect.DeepEqual(*full.Scan, want) {
		t.Errorf("full scan = %+v, want %+v", full.Scan, want)
	}
	approved, _ := job.Step("approved")
	if approved.Scan == nil || approved.Scan.Approve == nil || approved.Scan.Required != 0 || approved.Scan.Wait != DefaultScanWait {
		t.Errorf("approvers without required = %+v: required stays 0 (one) and wait the default", approved.Scan)
	}
}

func TestEcrPromoteRefusesBadScanGates(t *testing.T) {
	long := make([]string, 101)
	for i := range long {
		long[i] = fmt.Sprintf("user%d@example.com", i)
	}
	cases := []struct{ name, scan, fragment string }{
		{"unknown field", "{fail_on: high, bogus: 1}", `unknown field "bogus" in scan`},
		{"fail_on not a severity", "{fail_on: Severe}", `scan fail_on "Severe" is not one of low, medium, high, critical`},
		{"approve_on not a severity", "{approve_on: urgent, approve: {users: [a@example.com]}}", `scan approve_on "urgent" is not one of low, medium, high, critical`},
		{"neither gate", "{allow_unscanned: true}", "scan needs fail_on or approve_on"},
		{"approve_on without approve", "{approve_on: high}", "scan approve_on needs approve: who may approve"},
		{"approve without approve_on", "{fail_on: high, approve: {users: [a@example.com]}}", "scan approve is only used with approve_on"},
		{"approve_on not below fail_on", "{fail_on: high, approve_on: high, approve: {users: [a@example.com]}}", "scan approve_on (high) must be below fail_on (high): a finding at fail_on fails the leg"},
		{"wait not a duration", "{fail_on: high, wait: soon}", `scan wait "soon" is not a duration such as 30s or 10m`},
		{"wait below 1s", "{fail_on: high, wait: 500ms}", `scan wait "500ms" must be between 1s and 2h`},
		{"wait above 2h", "{fail_on: high, wait: 3h}", `scan wait "3h" must be between 1s and 2h`},
		{"approve with no groups or users", "{fail_on: high, approve_on: low, approve: {}}", "scan.approve must name groups or users"},
		{"required above the users", "{fail_on: high, approve_on: low, approve: {users: [a@example.com, b@example.com]}, required: 3}", "scan required (3) is more than the 2 users named"},
		{"required without approve", "{fail_on: high, required: 2}", "scan required is only used with approve"},
		{"required out of range", "{fail_on: high, approve_on: low, approve: {users: [a@example.com]}, required: 11}", "scan required is 11, must be between 1 and 10"},
		{"approver placeholder", `{fail_on: high, approve_on: low, approve: {groups: ["{team}"]}}`, `scan.approve.groups "{team}" must be a group name, not a placeholder`},
		{"approver not an email", "{fail_on: high, approve_on: low, approve: {users: [pavel]}}", `scan.approve.users "pavel" must be an email address`},
		{"too many approvers", "{fail_on: high, approve_on: low, approve: {users: [" + strings.Join(long, ", ") + "]}}", "scan.approve.users has 101 entries"},
		{"unknown approve field", "{fail_on: high, approve_on: low, approve: {who: a, users: [a@example.com]}}", `unknown field "who" in scan.approve`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := "  - {name: p, use: ecr-promote, group: backends, from: apps/api, scan: " + tc.scan + "}\n"
			_, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, step)))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestScanAndToRegionsAreOnlyForEcrPromote(t *testing.T) {
	cases := []struct{ field, value string }{
		{"scan", "{fail_on: high}"},
		{"to_regions", "[eu-west-1]"},
	}
	for _, tc := range cases {
		t.Run(tc.field, func(t *testing.T) {
			step := "  - {name: d, use: ecs-deploy, group: backends, " + tc.field + ": " + tc.value + "}\n"
			_, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, step)))
			expectProblem(t, problems, `step "d" uses "ecs-deploy"`)
			expectProblem(t, problems, tc.field+" is only allowed on ecr-promote steps")
		})
	}
}

func TestPromoteLocksCoverEveryRegion(t *testing.T) {
	step := Step{Use: "ecr-promote", Tag: "stable", ToRegions: []string{"eu-central-1", "eu-west-1"}}
	const destination = "111111111111.dkr.ecr.eu-central-1.amazonaws.com/apps/api"
	got := step.PromoteLocks(destination, "v1")
	want := []string{
		"ecr:111111111111:eu-central-1:apps/api:v1",
		"ecr:111111111111:eu-central-1:apps/api:stable",
		"ecr:111111111111:eu-west-1:apps/api:v1",
		"ecr:111111111111:eu-west-1:apps/api:stable",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("locks = %v, want %v: the primary region gets no second lock, and each extra region gets its own", got, want)
	}
}

func TestPromoteRegionURI(t *testing.T) {
	got, ok := PromoteRegionURI("111111111111.dkr.ecr.eu-central-1.amazonaws.com/apps/api", "us-east-1")
	if !ok || got != "111111111111.dkr.ecr.us-east-1.amazonaws.com/apps/api" {
		t.Errorf("PromoteRegionURI = %q, %v", got, ok)
	}
	if got, ok := PromoteRegionURI("apps/api", "us-east-1"); ok || got != "" {
		t.Errorf("a URI that does not parse = %q, %v; want \"\", false", got, ok)
	}
}

func TestPromoteExtraRegions(t *testing.T) {
	const destination = "111111111111.dkr.ecr.eu-central-1.amazonaws.com/apps/api"
	step := Step{Use: "ecr-promote", ToRegions: []string{"eu-central-1", "eu-west-1", "us-east-1"}}
	if got := strings.Join(step.PromoteExtraRegions(destination), ","); got != "eu-west-1,us-east-1" {
		t.Errorf("extra regions = %q, want the regions besides the primary, sorted", got)
	}
	if got := (Step{Use: "ecr-promote"}).PromoteExtraRegions(destination); got != nil {
		t.Errorf("no to_regions: extra regions = %v, want nil", got)
	}
	only := Step{Use: "ecr-promote", ToRegions: []string{"eu-central-1"}}
	if got := only.PromoteExtraRegions(destination); got != nil {
		t.Errorf("only the primary region: extra regions = %v, want nil", got)
	}
}

func always(Step) bool { return true }

// The actions that run the group's version from the service's repository are
// the ones a promote must be ordered before; the others never read it.
func TestStepDeploysImage(t *testing.T) {
	cases := []struct {
		step Step
		want bool
	}{
		{Step{Use: "ecs-deploy"}, true},
		{Step{Use: "ecs-run-task"}, true},
		{Step{Use: "lambda-deploy"}, true},
		{Step{Use: "lambda-deploy", From: "s3://builds/{version}.zip"}, false},
		{Step{Use: "lambda-deploy", From: "dist"}, false},
		{Step{Use: "ecs-restart"}, false},
		{Step{Use: "ecr-promote"}, false},
	}
	for _, tc := range cases {
		if got := tc.step.DeploysImage(); got != tc.want {
			t.Errorf("%s from %q: DeploysImage = %v, want %v", tc.step.Use, tc.step.From, got, tc.want)
		}
	}
}

// A promote or a deploy that its when skips for the service does not count.
func TestECRPromotionsForLeavesOutWhatWhenSkips(t *testing.T) {
	job := Job{Groups: []Group{{ID: "g"}}, Steps: []Step{
		{Name: "promote", Use: "ecr-promote", Group: "g"},
		{Name: "deploy", Use: "ecs-deploy", Group: "g", Needs: []Need{{Step: "promote", Scope: "step"}}},
	}}
	skip := func(name string) func(Step) bool { return func(s Step) bool { return s.Name != name } }
	if got := job.PromotionsFor("g", always); len(got) != 1 {
		t.Fatalf("promotions = %+v, want the promote", got)
	}
	if got := job.PromotionsFor("g", skip("promote")); len(got) != 0 {
		t.Errorf("a skipped promote brings nothing: %+v", got)
	}
	if got := job.PromotionsFor("g", skip("deploy")); len(got) != 0 {
		t.Errorf("a skipped deploy needs nothing: %+v", got)
	}
	if job.GroupHasPromote("g", skip("promote")) || !job.GroupHasPromote("g", always) {
		t.Error("GroupHasPromote must not count a skipped promote")
	}
	if job.GroupDeploysImage("g", skip("deploy")) || !job.GroupDeploysImage("g", always) {
		t.Error("GroupDeploysImage must not count a skipped deploy")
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

// The plan records one image digest per service, which an ecs-deploy uses, so
// a group cannot have an image-deploying step that waits for a promote beside
// one that does not: the second would be pinned to an image it does not wait for.
func TestECRPromoteRefusesImageStepsThatDisagreeAboutIt(t *testing.T) {
	const head = "  - {name: promote, use: ecr-promote, group: backends, from: apps/api, from_account: \"222222222222\"}\n" +
		"  - {name: deploy, use: ecs-deploy, group: backends, needs: [promote]}\n"
	cases := []struct {
		name, steps, fragment string
	}{
		{"a run-task that does not wait", head + "  - {name: cleanup, use: ecs-run-task, group: backends, command: [./manage]}\n",
			`step "cleanup" deploys the group's image but does not wait for ecr-promote step "promote", which step "deploy" waits for`},
		{"an image lambda-deploy that does not wait", head + "  - {name: fn, use: lambda-deploy, group: backends}\n",
			`step "fn" deploys the group's image but does not wait for ecr-promote step "promote", which step "deploy" waits for`},
		{"a second ecs-deploy that does not wait", head + "  - {name: deploy-2, use: ecs-deploy, group: backends}\n",
			`step "deploy-2" deploys the group's image but does not wait for ecr-promote step "promote", which step "deploy" waits for`},
		{"all of them wait", head + "  - {name: cleanup, use: ecs-run-task, group: backends, command: [./manage], needs: [deploy]}\n", ""},
		{"a deploy of a zip is not an image deploy", head + "  - {name: fn, use: lambda-deploy, group: backends, from: dist}\n", ""},
		{"none waits", "  - {name: promote, use: ecr-promote, group: backends, from: apps/api, from_account: \"222222222222\"}\n" +
			"  - {name: deploy, use: ecs-deploy, group: backends}\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, tc.steps)))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, promoteInventory(t, ""))
			if tc.fragment == "" {
				for _, p := range problems {
					if strings.Contains(p.Message, "deploys the group's image") {
						t.Fatalf("unexpected: %v", p)
					}
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

const signingProfileARN = "arn:aws:signer:eu-central-1:123456789012:/signing-profiles/release"

func TestEcrPromoteReadsSignedBy(t *testing.T) {
	job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, strings.Join([]string{
		"  - {name: plain, use: ecr-promote, group: backends, from: apps/api, signed_by: {profile: \"" + signingProfileARN + "\"}}",
		"  - {name: waited, use: ecr-promote, group: backends, from: apps/api, signed_by: {profile: \"" + signingProfileARN + "\", wait: 5m}}",
		"  - {name: versioned, use: ecr-promote, group: backends, from: apps/api, signed_by: {profile: \"" + signingProfileARN + "/AbCdEf1234\"}}",
		"",
	}, "\n"))))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	plain, _ := job.Step("plain")
	if plain.SignedBy == nil || plain.SignedBy.Profile != signingProfileARN || plain.SignedBy.Wait != DefaultSigningWait {
		t.Errorf("plain signed_by = %+v, want the profile and the default wait", plain.SignedBy)
	}
	waited, _ := job.Step("waited")
	if waited.SignedBy == nil || waited.SignedBy.Wait != 5*time.Minute {
		t.Errorf("waited signed_by = %+v, want a 5m wait", waited.SignedBy)
	}
	versioned, _ := job.Step("versioned")
	if versioned.SignedBy == nil || versioned.SignedBy.Profile != signingProfileARN+"/AbCdEf1234" {
		t.Errorf("versioned signed_by = %+v, want the versioned profile ARN", versioned.SignedBy)
	}
}

func TestEcrPromoteRefusesBadSignedBy(t *testing.T) {
	cases := []struct{ name, signedBy, fragment string }{
		{"missing profile", "{wait: 5m}", "signed_by needs profile: the ARN of an AWS Signer signing profile"},
		{"profile not an ARN", "{profile: release}", `signed_by profile "release" is not an AWS Signer signing profile ARN such as arn:aws:signer:eu-central-1:123456789012:/signing-profiles/release`},
		{"profile with a placeholder", `{profile: "arn:aws:signer:{region}:123456789012:/signing-profiles/release"}`, "signed_by profile cannot use placeholders: the profile an approver reads is fixed when the job is read"},
		{"wait not a duration", "{profile: \"" + signingProfileARN + "\", wait: soon}", `signed_by wait "soon" is not a duration such as 30s or 10m`},
		{"wait above 2h", "{profile: \"" + signingProfileARN + "\", wait: 3h}", `signed_by wait "3h" must be between 1s and 2h`},
		{"unknown field", "{profile: \"" + signingProfileARN + "\", bogus: 1}", `unknown field "bogus" in signed_by`},
		{"a string instead of a mapping", "\"" + signingProfileARN + "\"", "signed_by must be a mapping"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := "  - {name: p, use: ecr-promote, group: backends, from: apps/api, signed_by: " + tc.signedBy + "}\n"
			_, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, step)))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestEcrPromoteWithoutSignedByHasNone(t *testing.T) {
	job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, "  - {name: p, use: ecr-promote, group: backends, from: apps/api}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if step, _ := job.Step("p"); step.SignedBy != nil {
		t.Errorf("signed_by = %+v, want none when the step does not write it", step.SignedBy)
	}
}

func TestSignedByIsOnlyForEcrPromote(t *testing.T) {
	step := "  - {name: d, use: ecs-deploy, group: backends, signed_by: {profile: \"" + signingProfileARN + "\"}}\n"
	_, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, step)))
	expectProblem(t, problems, `step "d" uses "ecs-deploy"`)
	expectProblem(t, problems, "signed_by is only allowed on ecr-promote steps")
}
