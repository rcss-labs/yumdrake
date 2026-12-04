package spec

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func readFixture(t *testing.T, relative string) []byte {
	t.Helper()
	root, err := os.OpenRoot("testdata")
	if err != nil {
		t.Fatalf("open testdata: %v", err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(relative)
	if err != nil {
		t.Fatalf("read fixture %s: %v", relative, err)
	}
	return data
}

// parser wrappers reduce each parse function to the shared problem list.
func parseAccountsProblems(file string, data []byte) Problems {
	_, problems := ParseAccounts(file, data)
	return problems
}

func parseServiceProblems(file string, data []byte) Problems {
	_, problems := ParseService(file, data)
	return problems
}

func parseJobProblems(file string, data []byte) Problems {
	_, problems := ParseJob(file, data)
	return problems
}

func TestParseValidFixtures(t *testing.T) {
	t.Run("accounts", func(t *testing.T) {
		envs, problems := ParseAccounts("accounts.yaml", readFixture(t, "valid/accounts.yaml"))
		if len(problems) != 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		if len(envs) != 5 {
			t.Fatalf("got %d environments, want 5", len(envs))
		}
		labels := map[string]int{}
		accounts := map[string]bool{}
		for _, env := range envs {
			labels[env.Label]++
			accounts[env.AWSAccount] = true
		}
		if labels["dev"] != 3 || labels["preprod"] != 1 || labels["prod"] != 1 {
			t.Errorf("label counts = %v", labels)
		}
		if len(accounts) != 3 {
			t.Errorf("got %d distinct accounts, want 3", len(accounts))
		}
		if envs[0].Name != "hetzner-01" || envs[0].AWSAccount != "111111111111" || envs[0].Line == 0 {
			t.Errorf("first environment = %+v", envs[0])
		}
	})

	t.Run("backend-api", func(t *testing.T) {
		svc, problems := ParseService("services/backend-api.yaml", readFixture(t, "valid/services/backend-api.yaml"))
		if len(problems) != 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		if svc.Name != "backend-api" || svc.File != "services/backend-api.yaml" {
			t.Errorf("service = %q in %q", svc.Name, svc.File)
		}
		if len(svc.Environments) != 2 {
			t.Fatalf("got %d environments, want 2", len(svc.Environments))
		}
		hetzner := svc.Environments["hetzner-01"]
		if len(hetzner.EnvFiles) != 1 || len(hetzner.Tomls) != 1 {
			t.Fatalf("hetzner-01 env files = %d, tomls = %d", len(hetzner.EnvFiles), len(hetzner.Tomls))
		}
		file := hetzner.EnvFiles[0]
		if file.Source != "example-org/env-config-repo/hetzner-01/backend-api/backend-api.env" {
			t.Errorf("env file source = %q", file.Source)
		}
		if file.Destination != "s3://hetzner-01-config/env/backend-api/backend-api.env" {
			t.Errorf("env file destination = %q", file.Destination)
		}
		toml := hetzner.Tomls[0]
		if toml.Source != "s3://main-config-bucket/hetzner-01/backend-api.toml" ||
			toml.Destination != "s3://hetzner-01-config/toml/backend-api.toml" {
			t.Errorf("toml = %+v", toml)
		}
		prod := svc.Environments["prod-01"]
		if len(prod.EnvFiles) != 0 || len(prod.Tomls) != 0 || prod.ECSService == "" || prod.ECRRepository == "" {
			t.Errorf("prod-01 = %+v", prod)
		}
	})

	t.Run("orders", func(t *testing.T) {
		svc, problems := ParseService("services/orders.yaml", readFixture(t, "valid/services/orders.yaml"))
		if len(problems) != 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		if svc.Name != "orders" || len(svc.Environments) != 2 {
			t.Errorf("service = %+v", svc)
		}
	})

	t.Run("job", func(t *testing.T) {
		job, problems := ParseJob("jobs/deploy-backend.yaml", readFixture(t, "valid/jobs/deploy-backend.yaml"))
		if len(problems) != 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		if job.ID != "deploy-backend" || job.Title != "Backend and microservices" || job.SlackChannel != "#deployments" {
			t.Errorf("job header = %q %q %q", job.ID, job.Title, job.SlackChannel)
		}
		if !reflect.DeepEqual(job.Labels, []string{"dev", "preprod", "prod"}) {
			t.Errorf("labels = %v", job.Labels)
		}
		if job.Approval == nil || !reflect.DeepEqual(job.Approval.Labels, []string{"prod"}) || job.Approval.Expires != 24*time.Hour {
			t.Errorf("approval = %+v", job.Approval)
		}
		if job.Approval.Slack != "#approvers" {
			t.Errorf("approval slack = %q, want #approvers", job.Approval.Slack)
		}
		if len(job.Groups) != 2 || job.Groups[0].ID != "backends" || job.Groups[1].ID != "microservices" {
			t.Fatalf("groups = %+v", job.Groups)
		}
		if !reflect.DeepEqual(job.Groups[0].Services, []string{"backend-api"}) || job.Groups[0].Label != "Backend services" {
			t.Errorf("first group = %+v", job.Groups[0])
		}
		if len(job.Steps) != 4 {
			t.Fatalf("got %d steps, want 4", len(job.Steps))
		}
		roll := job.Steps[1]
		if roll.Use != "ecs-deploy" || roll.MaxParallel != 2 || roll.Timeout != 15*time.Minute {
			t.Errorf("roll-backends = %+v", roll)
		}
		wantNeeds := [][]Need{
			nil,
			{{Step: "config-backends", Scope: "step"}},
			nil,
			{{Step: "config-microservices", Scope: "service"}, {Step: "config-backends", Scope: "step"}},
		}
		for i, want := range wantNeeds {
			if len(job.Steps[i].Needs) == 0 && len(want) == 0 {
				continue
			}
			if !reflect.DeepEqual(withoutNeedLines(job.Steps[i].Needs), want) {
				t.Errorf("step %s needs = %+v, want %+v", job.Steps[i].Name, job.Steps[i].Needs, want)
			}
		}
	})
}

func TestParseNewActionsFixture(t *testing.T) {
	job, problems := ParseJob("jobs/operate-backend.yaml", readFixture(t, "valid/job-new-actions.yaml"))
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if len(job.Steps) != 4 {
		t.Fatalf("got %d steps, want 4", len(job.Steps))
	}
	restart, verify, shutdown, resume := job.Steps[0], job.Steps[1], job.Steps[2], job.Steps[3]
	if restart.Use != "ecs-restart" || restart.Timeout != 10*time.Minute {
		t.Errorf("restart = %+v", restart)
	}
	if verify.Use != "verify" || verify.StableFor != 45*time.Second || verify.Timeout != 5*time.Minute {
		t.Errorf("verify = %+v", verify)
	}
	if shutdown.Use != "ecs-shutdown" || shutdown.StableFor != 0 || shutdown.Count != 0 {
		t.Errorf("shutdown = %+v", shutdown)
	}
	if resume.Use != "ecs-resume" || resume.Count != 3 || resume.Timeout != 20*time.Minute {
		t.Errorf("resume = %+v", resume)
	}
}

func TestParseAppliesDefaults(t *testing.T) {
	t.Run("service without versions", func(t *testing.T) {
		svc, problems := ParseService("orders.yaml", readFixture(t, "valid/services/orders.yaml"))
		if len(problems) != 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		want := VersionRule{Pattern: `^v?\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`, Sort: "semver", Limit: 100}
		if svc.Versions != want {
			t.Errorf("versions = %+v, want %+v", svc.Versions, want)
		}
	})

	const jobWithoutExpires = `apiVersion: yumdrake/v1
kind: Job
job: deploy-backend
title: Backend
folder: Backend
environment:
  labels: [prod]
groups:
  backends:
    label: Backend services
    services: [backend-api]
approval:
  when:
    labels: [prod]
steps:
  - name: config-backends
    group: backends
    use: copy-config
  - name: roll-backends
    group: backends
    use: ecs-deploy
    needs: [config-backends]
`
	t.Run("job approval and needs", func(t *testing.T) {
		job, problems := ParseJob("job.yaml", []byte(jobWithoutExpires))
		if len(problems) != 0 {
			t.Fatalf("unexpected problems: %v", problems)
		}
		if job.Approval == nil || job.Approval.Expires != 24*time.Hour {
			t.Errorf("approval = %+v, want expires 24h", job.Approval)
		}
		if got := job.Steps[1].Needs; len(got) != 1 || withoutNeedLines(got)[0] != (Need{Step: "config-backends", Scope: "step"}) {
			t.Errorf("needs = %+v, want one step-scoped need", got)
		}
		if job.Steps[0].Timeout != 0 || job.Steps[0].MaxParallel != 0 {
			t.Errorf("unset timeout and max_parallel should be zero: %+v", job.Steps[0])
		}
	})
}

func TestApprovalSlackNoneParses(t *testing.T) {
	data := bytes.Replace(readFixture(t, "invalid/job-approval-slack-case.yaml"), []byte("slack: None"), []byte("slack: none"), 1)
	job, problems := ParseJob("job.yaml", data)
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if job.Approval == nil || job.Approval.Slack != ApprovalSlackNone {
		t.Errorf("approval = %+v, want slack %q", job.Approval, ApprovalSlackNone)
	}
}

func TestParseReportsLineNumbers(t *testing.T) {
	problems := parseJobProblems("jobs/bad.yaml", readFixture(t, "invalid/job-use-build.yaml"))
	if len(problems) != 1 {
		t.Fatalf("got %d problems, want 1: %v", len(problems), problems)
	}
	if problems[0].Line != 15 {
		t.Errorf("line = %d, want 15", problems[0].Line)
	}
	if problems[0].File != "jobs/bad.yaml" || !strings.Contains(problems[0].Message, "build") {
		t.Errorf("problem = %+v", problems[0])
	}
}

func TestParseRejections(t *testing.T) {
	tests := []struct {
		name     string
		fixture  string
		parse    func(string, []byte) Problems
		fragment string
	}{
		{"missing apiVersion", "job-missing-apiversion", parseJobProblems, `missing required field "apiVersion"`},
		{"apiVersion v2", "job-apiversion-v2", parseJobProblems, "yumdrake/v2"},
		{"wrong kind", "job-wrong-kind", parseJobProblems, `wrong kind "Service"`},
		{"unknown top-level field", "job-unknown-top-field", parseJobProblems, `unknown field "not_a_field"`},
		{"unknown step field", "job-unknown-step-field", parseJobProblems, `unknown field "colour"`},
		{"job id of digits only", "job-id-digits-only", parseJobProblems, `job "7" is invalid: a job id needs at least one letter, so it cannot be confused with a job's number`},
		{"use run", "job-use-run", parseJobProblems, `step use "run"`},
		{"use restart", "job-use-restart", parseJobProblems, `step use "restart"`},
		{"stable_for on ecs-restart", "job-stable-for-on-restart", parseJobProblems, "stable_for is only allowed on verify steps"},
		{"stable_for over an hour", "job-stable-for-too-long", parseJobProblems, "stable_for"},
		{"count on verify", "job-count-on-verify", parseJobProblems, "count is only allowed on ecs-resume and asg-action steps"},
		{"count zero", "job-count-zero", parseJobProblems, "count is 0, must be between 1 and 10000"},
		{"upper-case label", "accounts-label-uppercase", parseAccountsProblems, `label "Prod"`},
		{"label with a leading digit", "accounts-label-leading-digit", parseAccountsProblems, `label "1dev"`},
		{"label of 33 characters", "accounts-label-too-long", parseAccountsProblems, `label "abcdefghijklmnopqrstuvwxyz0123456"`},
		{"label with a space", "accounts-label-space", parseAccountsProblems, `label "pre prod"`},
		{"empty label", "accounts-label-empty", parseAccountsProblems, "label must not be empty"},
		{"aws_account bare number", "accounts-aws-account-number", parseAccountsProblems, "quoted string"},
		{"aws_account 11 digits", "accounts-aws-account-11-digits", parseAccountsProblems, `aws_account "11111111111"`},
		{"aws_account on an environment", "accounts-aws-account-on-environment", parseAccountsProblems, `unknown field "aws_account"`},
		{"account without environments list", "accounts-empty-environments", parseAccountsProblems, `account "111111111111" must have at least one environment`},
		{"account missing environments", "accounts-missing-environments", parseAccountsProblems, `missing required field "environments"`},
		{"same account twice", "accounts-duplicate-account", parseAccountsProblems, `aws_account "111111111111" is listed more than once (first on line 4)`},
		{"no accounts", "accounts-none", parseAccountsProblems, "no accounts defined"},
		{"ecs_service bare name", "service-ecs-bare-name", parseServiceProblems, `ecs_service "backend-api"`},
		{"ecr_repository without host", "service-ecr-no-registry", parseServiceProblems, `ecr_repository "backend-api"`},
		{"source_env_path two parts", "service-source-two-parts", parseServiceProblems, "example-org/backend-api.env"},
		{"source_env_path with dot segments", "service-source-dot-segments", parseServiceProblems, "must not contain"},
		{"env file name with a slash", "service-env-name-slash", parseServiceProblems, `env file name "conf/backend-api.env" must not contain "/"`},
		{"toml name with a slash", "service-toml-name-slash", parseServiceProblems, `toml name "conf/backend-api.toml" must not contain "/"`},
		{"destination not s3", "service-destination-not-s3", parseServiceProblems, "s3://"},
		{"pattern does not compile", "service-pattern-invalid", parseServiceProblems, `versions.pattern "("`},
		{"limit zero", "service-limit-zero", parseServiceProblems, "versions.limit is 0"},
		{"max_parallel zero", "job-max-parallel-zero", parseJobProblems, "max_parallel is 0"},
		{"timeout on copy-config", "job-timeout-on-copy-config", parseJobProblems, "timeout is not allowed on copy-config steps"},
		{"needs scope leg", "job-needs-scope-leg", parseJobProblems, `needs scope "leg"`},
		{"slack without hash", "job-slack-no-hash", parseJobProblems, `notify.slack "deployments" must start with #`},
		{"approval slack without hash", "job-approval-slack-bad", parseJobProblems, `approval.slack "approvers" must be a channel starting with # or none`},
		{"approval slack unquoted hash", "job-approval-slack-empty", parseJobProblems, `approval.slack "" must be a channel starting with # or none`},
		{"approval slack wrong case none", "job-approval-slack-case", parseJobProblems, `approval.slack "None" must be a channel starting with # or none`},
		{"approval slack hash only", "job-approval-slack-hash-only", parseJobProblems, `approval.slack "#" must be a channel starting with # or none`},
		{"approval slack with space", "job-approval-slack-space", parseJobProblems, `approval.slack "# x" must be a channel starting with # or none`},
		{"upper-case job id", "job-uppercase-id", parseJobProblems, `job id "Deploy-Backend"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems := tt.parse(tt.fixture+".yaml", readFixture(t, "invalid/"+tt.fixture+".yaml"))
			if len(problems) != 1 {
				t.Fatalf("each fixture holds one mistake; got %d problems: %v", len(problems), problems)
			}
			for _, problem := range problems {
				if problem.File != tt.fixture+".yaml" {
					t.Errorf("problem file = %q", problem.File)
				}
				if strings.Contains(problem.Message, tt.fragment) {
					return
				}
			}
			t.Errorf("no problem mentions %q: %v", tt.fragment, problems)
		})
	}
}

// An account whose id is unusable has no id to quote; the problem must not print `account ""`.
func TestParseEmptyAccountWithUnusableIDOmitsBlankID(t *testing.T) {
	problems := parseAccountsProblems("accounts-empty-environments-bad-id.yaml", readFixture(t, "invalid/accounts-empty-environments-bad-id.yaml"))
	var found bool
	for _, problem := range problems {
		if strings.Contains(problem.Message, `account ""`) {
			t.Errorf("message names an empty account id: %q", problem.Message)
		}
		if strings.Contains(problem.Message, "account must have at least one environment") {
			found = true
		}
	}
	if !found {
		t.Errorf("no problem says %q: %v", "account must have at least one environment", problems)
	}
}

func TestSourceEnvPathRefusesDotSegmentsAndEscapes(t *testing.T) {
	base := string(readFixture(t, "invalid/service-source-two-parts.yaml"))
	service := func(path string) Problems {
		text := strings.Replace(base, "example-org/backend-api.env", path, 1)
		return parseServiceProblems("service.yaml", []byte(text))
	}
	refused := map[string]string{
		"dot-dot":        "org/repo/../x.env",
		"single dot":     "org/repo/./x.env",
		"leading dotdot": "org/../repo/x.env",
		"encoded dots":   "org/repo/%2e%2e/x.env",
		"backslash":      `org/repo/a\b.env`,
		"control char":   `"org/repo/a\u0001b.env"`,
	}
	for name, path := range refused {
		t.Run("refuses "+name, func(t *testing.T) {
			problems := service(path)
			if len(problems) != 1 || !strings.Contains(problems[0].Message, "must not contain") || problems[0].Line == 0 {
				t.Fatalf("problems = %v, want one that names the line and says the path must not contain it", problems)
			}
		})
	}
	// Control: dots inside names are ordinary.
	for _, path := range []string{"org/repo/a.b/c..d.env", "org/repo/.hidden/x.env"} {
		if problems := service(path); len(problems) != 0 {
			t.Errorf("%q: unexpected problems %v", path, problems)
		}
	}
}

func TestParseNeverPanics(t *testing.T) {
	billionLaughs := "a: &a [x, x, x, x, x, x, x, x, x]\n" +
		"b: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a]\n" +
		"c: &c [*b, *b, *b, *b, *b, *b, *b, *b, *b]\n" +
		"d: &d [*c, *c, *c, *c, *c, *c, *c, *c, *c]\n" +
		"e: &e [*d, *d, *d, *d, *d, *d, *d, *d, *d]\n" +
		"f: &f [*e, *e, *e, *e, *e, *e, *e, *e, *e]\n" +
		"g: &g [*f, *f, *f, *f, *f, *f, *f, *f, *f]\n" +
		"h: &h [*g, *g, *g, *g, *g, *g, *g, *g, *g]\n" +
		"i: [*h, *h, *h, *h, *h, *h, *h, *h, *h]\n"

	tests := []struct {
		name string
		data string
	}{
		{"empty", ""},
		{"only a comment", "# nothing here\n"},
		{"tab indentation", "apiVersion: yumdrake/v1\nkind: Job\nsteps:\n\t- name: x\n"},
		{"duplicate key", "apiVersion: yumdrake/v1\nkind: Job\njob: a\njob: b\n"},
		{"two documents", "apiVersion: yumdrake/v1\nkind: Job\n---\napiVersion: yumdrake/v1\nkind: Job\n"},
		{"sequence at root", "- a\n- b\n"},
		{"scalar at root", "just text\n"},
		{"null document", "---\n"},
		{"1 MB of nested a:", strings.Repeat("a: ", 350000)},
		{"deeply nested flow sequences", strings.Repeat("[", 400000) + strings.Repeat("]", 400000)},
		{"deeply nested block mappings", func() string {
			var b strings.Builder
			for i := 0; i < 5000; i++ {
				b.WriteString(strings.Repeat(" ", i) + "a:\n")
			}
			return b.String()
		}()},
		{"alias expansion bomb", billionLaughs},
		{"binary junk", "\x00\x01\x02\xff\xfe: [\n"},
	}
	functions := []struct {
		name  string
		parse func(string, []byte) Problems
	}{
		{"accounts", parseAccountsProblems},
		{"service", parseServiceProblems},
		{"job", parseJobProblems},
	}
	for _, tt := range tests {
		for _, fn := range functions {
			t.Run(tt.name+"/"+fn.name, func(t *testing.T) {
				start := time.Now()
				problems := fn.parse("hostile.yaml", []byte(tt.data))
				if len(problems) == 0 {
					t.Fatal("expected at least one problem")
				}
				if elapsed := time.Since(start); elapsed > 5*time.Second {
					t.Errorf("parse took %s", elapsed)
				}
			})
		}
	}
}

func TestParseHostileInputsReportLines(t *testing.T) {
	tests := []struct {
		name     string
		data     string
		wantLine int
		fragment string
	}{
		{"duplicate key", "apiVersion: yumdrake/v1\nkind: Job\njob: a\njob: b\n", 4, "job"},
		{"second document", "apiVersion: yumdrake/v1\nkind: Job\n---\nkind: Job\n", 4, "document"},
		{"alias", "apiVersion: yumdrake/v1\nkind: Job\nx: &a one\ny: *a\n", 4, "alias"},
		{"tab indentation", "apiVersion: yumdrake/v1\nkind: Job\nsteps:\n\t- name: x\n", 4, ""},
		{"sequence at root", "- a\n- b\n", 1, "mapping"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems := parseJobProblems("job.yaml", []byte(tt.data))
			for _, problem := range problems {
				if problem.Line == tt.wantLine && strings.Contains(problem.Message, tt.fragment) {
					return
				}
			}
			t.Errorf("no problem on line %d mentioning %q: %v", tt.wantLine, tt.fragment, problems)
		})
	}
}

func TestProblemsSortedAndFormatted(t *testing.T) {
	problems := Problems{
		{File: "b.yaml", Line: 1, Message: "third"},
		{File: "a.yaml", Line: 9, Message: "second"},
		{File: "a.yaml", Line: 2, Message: "first"},
	}
	got := problems.Sorted().Error()
	want := "a.yaml:2: first\na.yaml:9: second\nb.yaml:1: third"
	if got != want {
		t.Errorf("formatted problems:\n%s\nwant:\n%s", got, want)
	}
	if problems[0].Message != "third" {
		t.Error("Sorted must not reorder the receiver")
	}
}

func TestParseReturnsSortedProblemsOnEarlyExit(t *testing.T) {
	// A wrong kind stops parsing early; the apiVersion problem on line 3 must
	// still not come before the kind problem on line 1.
	data := "kind: Service\nx: 1\napiVersion: yumdrake/v9\n"
	problems := parseJobProblems("job.yaml", []byte(data))
	if len(problems) < 2 {
		t.Fatalf("expected kind and apiVersion problems, got %v", problems)
	}
	for i := 1; i < len(problems); i++ {
		if problems[i-1].Line > problems[i].Line {
			t.Fatalf("problems out of order: %v", problems)
		}
	}
}

func TestParseNestingDepthCap(t *testing.T) {
	var builder strings.Builder
	builder.WriteString("apiVersion: yumdrake/v1\nkind: Job\n")
	for i := 0; i < 40; i++ {
		builder.WriteString(strings.Repeat("  ", i) + "k:\n")
	}
	problems := parseJobProblems("job.yaml", []byte(builder.String()))
	for _, problem := range problems {
		if strings.Contains(problem.Message, "nested deeper") {
			if problem.Line < 3 {
				t.Errorf("depth problem has line %d", problem.Line)
			}
			return
		}
	}
	t.Errorf("no depth problem: %v", problems)
}

func TestGroupLabelIsOptional(t *testing.T) {
	data := `apiVersion: yumdrake/v1
kind: Job
job: deploy-backend
title: Backend
folder: Backend
environment:
  labels: [dev]
groups:
  backends:
    services: [backend-api]
steps:
  - name: config-backends
    group: backends
    use: copy-config
`
	job, problems := ParseJob("job.yaml", []byte(data))
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if job.Groups[0].Label != "" {
		t.Errorf("label = %q, want empty", job.Groups[0].Label)
	}
}

func TestModelJSONRoundTrip(t *testing.T) {
	job, problems := ParseJob("job.yaml", readFixture(t, "valid/jobs/deploy-backend.yaml"))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	svc, problems := ParseService("s.yaml", readFixture(t, "valid/services/backend-api.yaml"))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	envs, problems := ParseAccounts("a.yaml", readFixture(t, "valid/accounts.yaml"))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	for name, value := range map[string]any{"job": job, "service": svc, "environments": envs} {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		decoded := reflect.New(reflect.TypeOf(value))
		if err := json.Unmarshal(encoded, decoded.Interface()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(decoded.Elem().Interface(), value) {
			t.Errorf("%s did not round-trip", name)
		}
	}
	encoded, _ := json.Marshal(envs[0])
	if !strings.Contains(string(encoded), `"aws_account":"111111111111"`) {
		t.Errorf("environment JSON lacks snake_case aws_account: %s", encoded)
	}
	encoded, _ = json.Marshal(job.Steps[1])
	if !strings.Contains(string(encoded), `"max_parallel":2`) {
		t.Errorf("step JSON lacks snake_case max_parallel: %s", encoded)
	}
}

// withoutNeedLines clears Need.Line so tests can compare the logical content.
func withoutNeedLines(needs []Need) []Need {
	out := append([]Need(nil), needs...)
	for i := range out {
		out[i].Line = 0
	}
	return out
}

func TestParseJobRecordsLinesOfNeedsAndLabels(t *testing.T) {
	job, problems := ParseJob("job.yaml", readFixture(t, "valid/jobs/deploy-backend.yaml"))
	if len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	if job.LabelsLine != 8 {
		t.Errorf("LabelsLine = %d, want 8", job.LabelsLine)
	}
	if job.Approval == nil || job.Approval.Line != 20 {
		t.Errorf("Approval = %+v, want Line 20", job.Approval)
	}
	if got := job.Steps[1].Needs[0].Line; got != 36 { // scalar need
		t.Errorf("scalar need line = %d, want 36", got)
	}
	needs := job.Steps[3].Needs // mapping needs, with and without scope
	if needs[0].Line != 44 || needs[1].Line != 46 {
		t.Errorf("mapping need lines = %d, %d, want 44, 46", needs[0].Line, needs[1].Line)
	}
}

func TestParseAccountsFlattensEnvironments(t *testing.T) {
	envs, problems := ParseAccounts("accounts.yaml", readFixture(t, "valid/accounts.yaml"))
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	want := []struct{ name, account string }{
		{"hetzner-01", "111111111111"},
		{"dev-02", "222222222222"},
		{"dev-03", "222222222222"},
		{"preprod-01", "333333333333"},
		{"prod-01", "333333333333"},
	}
	if len(envs) != len(want) {
		t.Fatalf("got %d environments, want %d", len(envs), len(want))
	}
	for i, w := range want {
		if envs[i].Name != w.name || envs[i].AWSAccount != w.account || envs[i].Line == 0 {
			t.Errorf("environment %d = %+v, want %s in account %s", i, envs[i], w.name, w.account)
		}
	}
}

func TestParseAccountsRejectionsCarryLines(t *testing.T) {
	tests := []struct {
		fixture string
		line    int
	}{
		{"accounts-duplicate-account", 8},
		{"accounts-empty-environments", 5},
		{"accounts-none", 3},
		{"accounts-aws-account-on-environment", 8},
	}
	for _, tt := range tests {
		t.Run(tt.fixture, func(t *testing.T) {
			problems := parseAccountsProblems(tt.fixture+".yaml", readFixture(t, "invalid/"+tt.fixture+".yaml"))
			if len(problems) != 1 || problems[0].Line != tt.line {
				t.Fatalf("problems = %v, want one on line %d", problems, tt.line)
			}
		})
	}
}
