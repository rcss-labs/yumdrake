package spec

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const snykImage = "123456789012.dkr.ecr.eu-central-1.amazonaws.com/apps/api:1.2.3"

func snykStep(fields string) string {
	return "  - {name: check, use: snyk-check, group: backends, " + fields + "}\n"
}

func parseSnyk(t *testing.T, step string) (Job, Problems) {
	t.Helper()
	return ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup, step)))
}

func TestScanSources(t *testing.T) {
	step := func(sources string) string {
		return "  - {name: p, use: ecr-promote, group: backends, from: apps/api, scan: {fail_on: high" + sources + "}}\n"
	}
	t.Run("left out is nil", func(t *testing.T) {
		job, problems := parseSnyk(t, step(""))
		if len(problems) > 0 {
			t.Fatalf("parse: %v", problems)
		}
		if got := job.Steps[0].Scan.Sources; got != nil {
			t.Errorf("Sources = %v, want nil", got)
		}
	})
	t.Run("written order is kept", func(t *testing.T) {
		for _, tc := range []struct {
			written string
			want    []string
		}{
			{"[snyk, ecr]", []string{"snyk", "ecr"}},
			{"[ecr, snyk]", []string{"ecr", "snyk"}},
			{"[snyk]", []string{"snyk"}},
		} {
			job, problems := parseSnyk(t, step(", sources: "+tc.written))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			if got := job.Steps[0].Scan.Sources; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("sources %s = %v, want %v", tc.written, got, tc.want)
			}
		}
	})
	cases := []struct{ name, sources, fragment string }{
		{"empty", "[]", "scan sources must not be empty"},
		{"unknown", "[trivy]", `scan sources "trivy" is not one of ecr, snyk`},
		{"duplicate", "[snyk, ecr, snyk]", "scan sources lists snyk twice"},
		{"placeholder", `["{source}"]`, "scan sources cannot use placeholders"},
		{"not a list", "snyk", "scan sources must be a list"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSnyk(t, step(", sources: "+tc.sources))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestSnykCheckParses(t *testing.T) {
	job, problems := parseSnyk(t, snykStep("image: "+snykImage+", fail_on: critical, approve_on: high, approve: {groups: [security], users: [pavel@example.com]}, required: 2, wait: 5m, allow_unscanned: true"))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step := job.Steps[0]
	if step.Image != snykImage {
		t.Errorf("Image = %q", step.Image)
	}
	if step.Scan != nil && step.Scan.Approve != nil {
		step.Scan.Approve.Line = 0
	}
	want := ScanGate{FailOn: "critical", ApproveOn: "high", Wait: 5 * time.Minute, AllowUnscanned: true, Required: 2,
		Approve: &Approvers{Groups: []string{"security"}, Users: []string{"pavel@example.com"}},
		Sources: []string{ScanSourceSnyk}}
	if step.Scan == nil || !reflect.DeepEqual(*step.Scan, want) {
		t.Errorf("Scan = %+v, want %+v", step.Scan, want)
	}
	if class, err := step.ChangeClass(); err != nil || class != ReadsOnly {
		t.Errorf("change class = %q, %v", class, err)
	}
	if !slices.Contains(Actions, UseSnykCheck) {
		t.Errorf("Actions = %v, want it to list %q", Actions, UseSnykCheck)
	}

	job, problems = parseSnyk(t, snykStep("image: "+snykImage+", fail_on: high"))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if scan := job.Steps[0].Scan; scan.Wait != DefaultScanWait || scan.Approve != nil || !reflect.DeepEqual(scan.Sources, []string{ScanSourceSnyk}) {
		t.Errorf("fail_on only: Scan = %+v, want the default wait, no approvers and the snyk source", scan)
	}
}

func TestSnykCheckFailOnLeavesDriftAlone(t *testing.T) {
	const drift = "  - {name: drift, use: terraducktel-drift, group: backends, connection: main, workspace: net, fail_on: drifted}\n"
	if _, problems := parseSnyk(t, drift); len(problems) > 0 {
		t.Fatalf("terraducktel-drift fail_on: %v", problems)
	}
	_, problems := parseSnyk(t, "  - {name: p, use: ecr-promote, group: backends, from: apps/api, fail_on: high}\n")
	expectProblem(t, problems, "fail_on is only allowed on terraducktel-drift and snyk-check steps")
	_, problems = parseSnyk(t, snykStep("image: "+snykImage+", fail_on: drifted"))
	expectProblem(t, problems, `fail_on "drifted" is not one of low, medium, high, critical`)
}

func TestSnykCheckImage(t *testing.T) {
	const repo = "123456789012.dkr.ecr.eu-central-1.amazonaws.com/apps/api"
	digest := "sha256:" + strings.Repeat("a", 64)
	ok := []string{
		repo + ":1.2.3",
		repo + "@" + digest,
		"123456789012.dkr.ecr.cn-north-1.amazonaws.com.cn/api:v1",
		"{account}.dkr.ecr.{region}.amazonaws.com/apps/{service}:{version}",
	}
	for _, image := range ok {
		t.Run("ok "+image, func(t *testing.T) {
			job, problems := parseSnyk(t, snykStep("image: \""+image+"\", fail_on: high"))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			if job.Steps[0].Image != image {
				t.Errorf("Image = %q, want %q", job.Steps[0].Image, image)
			}
		})
	}
	cases := []struct{ name, image, fragment string }{
		{"both", repo + ":1.2.3@" + digest, "names both a tag and a digest"},
		{"neither", repo, "needs a tag or a digest"},
		{"not ECR", "docker.io/library/nginx:1.27", "is not an ECR image"},
		{"bad digest", repo + "@sha256:abc", "a digest must look like sha256:<64 hex characters>"},
		{"empty tag", repo + ":", "has an empty tag"},
		{"bad account", "1234.dkr.ecr.eu-central-1.amazonaws.com/api:1", "is not an ECR image"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSnyk(t, snykStep("image: \""+tc.image+"\", fail_on: high"))
			expectProblem(t, problems, tc.fragment)
		})
	}
	t.Run("missing", func(t *testing.T) {
		_, problems := parseSnyk(t, snykStep("fail_on: high"))
		expectProblem(t, problems, "image")
	})
	t.Run("checked once the placeholders are filled in", func(t *testing.T) {
		job, problems := parseSnyk(t, snykStep(`image: "{image}", fail_on: high`))
		if len(problems) > 0 {
			t.Fatalf("parse: %v", problems)
		}
		step, err := job.Steps[0].Expand(map[string]string{"image": "docker.io/library/nginx:1.27"})
		if err != nil {
			t.Fatalf("Expand: %v", err)
		}
		if got := strings.Join(step.CheckExpanded(), "; "); !strings.Contains(got, "is not an ECR image") {
			t.Errorf("CheckExpanded = %q, want the ECR shape refused", got)
		}
		step, err = job.Steps[0].Expand(map[string]string{"image": snykImage})
		if err != nil || len(step.CheckExpanded()) > 0 {
			t.Errorf("filled in ok: err %v, problems %v", err, step.CheckExpanded())
		}
	})
}

func TestSnykCheckGateRules(t *testing.T) {
	cases := []struct{ name, fields, fragment string }{
		{"unknown field", "fail_on: high, bogus: 1", `unknown field "bogus"`},
		{"fail_on not a severity", "fail_on: Severe", `fail_on "Severe" is not one of low, medium, high, critical`},
		{"approve_on not a severity", "approve_on: urgent, approve: {users: [a@example.com]}", `approve_on "urgent" is not one of low, medium, high, critical`},
		{"neither gate", "allow_unscanned: true", "snyk-check needs fail_on or approve_on"},
		{"approve_on without approve", "approve_on: high", "approve_on needs approve: who may approve"},
		{"approve without approve_on", "fail_on: high, approve: {users: [a@example.com]}", "approve is only used with approve_on"},
		{"approve_on not below fail_on", "fail_on: high, approve_on: high, approve: {users: [a@example.com]}", "approve_on (high) must be below fail_on (high): a finding at fail_on fails the leg"},
		{"wait not a duration", "fail_on: high, wait: soon", `wait "soon" is not a duration such as 30s or 10m`},
		{"wait below 1s", "fail_on: high, wait: 500ms", `wait "500ms" must be between 1s and 2h`},
		{"wait above 2h", "fail_on: high, wait: 3h", `wait "3h" must be between 1s and 2h`},
		{"approve with no one", "fail_on: high, approve_on: low, approve: {}", "approve must name groups or users"},
		{"required above the users", "fail_on: high, approve_on: low, approve: {users: [a@example.com, b@example.com]}, required: 3", "required (3) is more than the 2 users named"},
		{"required without approve", "fail_on: high, required: 2", "required is only used with approve"},
		{"required out of range", "fail_on: high, approve_on: low, approve: {users: [a@example.com]}, required: 11", "required is 11, must be between 1 and 10"},
		{"approver placeholder", `fail_on: high, approve_on: low, approve: {groups: ["{team}"]}`, `approve.groups "{team}" must be a group name, not a placeholder`},
		{"approver not an email", "fail_on: high, approve_on: low, approve: {users: [pavel]}", `approve.users "pavel" must be an email address`},
		{"scan block", "fail_on: high, scan: {fail_on: high}", "scan is only allowed on ecr-promote steps"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseSnyk(t, snykStep("image: "+snykImage+", "+tc.fields))
			expectProblem(t, problems, tc.fragment)
			for _, p := range problems {
				if strings.Contains(p.Message, "scan fail_on") || strings.Contains(p.Message, "scan approve") || strings.Contains(p.Message, "scan wait") {
					t.Errorf("message %q keeps the scan prefix", p.Message)
				}
			}
		})
	}
}

func TestSnykCheckRepoModeRefused(t *testing.T) {
	const message = "snyk-check takes image only: Snyk's API does not say which commit a project was tested at, so a repository cannot be checked against the commit being deployed"
	for _, fields := range []string{
		"repo: acme/api, fail_on: high",
		"image: " + snykImage + ", repo: acme/api, fail_on: high",
		"image: " + snykImage + ", branch: main, fail_on: high",
		"repo: acme/api, branch: main, fail_on: high",
	} {
		t.Run(fields, func(t *testing.T) {
			_, problems := parseSnyk(t, snykStep(fields))
			expectProblem(t, problems, message)
			n := 0
			for _, p := range problems {
				if strings.Contains(p.Message, message) {
					n++
				}
			}
			if n != 1 {
				t.Errorf("the refusal is reported %d times, want once", n)
			}
		})
	}
}

// Step.Approvers is what makes a step pause for an approval before its leg
// (the approval step, terraducktel-apply, terragrunt-apply). A snyk-check's
// approve belongs to its gate and is asked only when findings reach approve_on.
func TestSnykCheckApproveIsNotStepApproval(t *testing.T) {
	if NeedsApprove(UseSnykCheck) || slices.Contains(ApproveSteps, UseSnykCheck) {
		t.Fatal("snyk-check must not be in ApproveSteps")
	}
	job, problems := parseSnyk(t, snykStep("image: "+snykImage+", approve_on: high, approve: {groups: [security]}"))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step := job.Steps[0]
	if step.Approvers != nil || step.Required != 0 || step.Expires != 0 {
		t.Errorf("step approval = %+v, required %d, expires %v: want none", step.Approvers, step.Required, step.Expires)
	}
	if step.Scan == nil || step.Scan.Approve == nil || !reflect.DeepEqual(step.Scan.Approve.Groups, []string{"security"}) {
		t.Errorf("Scan.Approve = %+v, want the security group", step.Scan)
	}
	// fail_on alone needs no approve, unlike terraducktel-apply.
	if _, problems := parseSnyk(t, snykStep("image: "+snykImage+", fail_on: high")); len(problems) > 0 {
		t.Errorf("fail_on without approve: %v", problems)
	}
}

func TestSnykCheckOutputs(t *testing.T) {
	if got, want := FixedOutputs(UseSnykCheck, ""), []string{"digest", "verdict"}; !reflect.DeepEqual(got, want) {
		t.Errorf("outputs = %v, want %v", got, want)
	}
}

func TestSnykCheckFieldsAreOnlyForSnykCheck(t *testing.T) {
	for _, field := range []string{"approve_on: high", "wait: 5m", "allow_unscanned: true"} {
		t.Run(field, func(t *testing.T) {
			_, problems := parseSnyk(t, "  - {name: d, use: ecs-deploy, group: backends, "+field+"}\n")
			key := strings.Split(field, ":")[0]
			want := key + " is only allowed on snyk-check steps"
			if key == "wait" {
				want = "wait is only allowed on snyk-check and k8s-cronjob and lambda-check steps"
			}
			expectProblem(t, problems, want)
		})
	}
}
