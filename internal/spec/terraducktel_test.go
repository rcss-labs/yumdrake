package spec

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const tdtApplyBase = "  - {name: net, use: terraducktel-apply, group: site, connection: main, "
const tdtApprove = "approve: {groups: [platform]}"

func parseTDT(t *testing.T, steps string) (Job, Problems) {
	t.Helper()
	return ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps+"\n")))
}

func mustParseTDT(t *testing.T, steps string) Step {
	t.Helper()
	job, problems := parseTDT(t, steps)
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	return job.Steps[0]
}

func TestTerraDuckTelStepsParse(t *testing.T) {
	t.Run("apply with every field", func(t *testing.T) {
		step := mustParseTDT(t, `  - name: net
    use: terraducktel-apply
    group: site
    connection: main
    workspace: net-{env}
    branch: main
    variables: {image_tag: "{version}", region: eu-west-1}
    secret_variables: {db_password: payments_db_password}
    allow_destroy: true
    approve: {groups: [platform], users: [alice@example.com]}
`)
		want := &TerraDuckTelStep{
			Connection:      "main",
			Workspace:       TerraDuckTelWorkspace{Name: "net-{env}"},
			Branch:          "main",
			Variables:       map[string]string{"image_tag": "{version}", "region": "eu-west-1"},
			SecretVariables: map[string]string{"db_password": "payments_db_password"},
			AllowDestroy:    true,
			Approve:         &TerraDuckTelApprove{Groups: []string{"platform"}, Users: []string{"alice@example.com"}},
		}
		if !reflect.DeepEqual(step.TerraDuckTel, want) {
			t.Fatalf("TerraDuckTel = %+v, want %+v", step.TerraDuckTel, want)
		}
		if !step.NeedsVersion() {
			t.Error("a variable written as {version} needs a version")
		}
		if class, err := step.ChangeClass(); err != nil || class != ChangesOwnAccountOnly {
			t.Errorf("change class = %q, %v", class, err)
		}
	})
	t.Run("apply by tags, lower-cased", func(t *testing.T) {
		step := mustParseTDT(t, tdtApplyBase+`workspace: {tags: {Team: payments, env: "{env}", any: ""}}, `+tdtApprove+"}")
		want := TerraDuckTelWorkspace{Tags: map[string]string{"team": "payments", "env": "{env}", "any": ""}}
		if !reflect.DeepEqual(step.TerraDuckTel.Workspace, want) {
			t.Errorf("workspace = %+v, want %+v", step.TerraDuckTel.Workspace, want)
		}
		if step.NeedsVersion() {
			t.Error("a step with no {version} needs no version")
		}
	})
	t.Run("plan", func(t *testing.T) {
		step := mustParseTDT(t, `  - {name: check, use: terraducktel-plan, group: site, connection: main, workspace: net, branch: "feat/x", variables: {a: b}, secret_variables: {s: my_secret}, expect: no-changes, allow_failure: true}`)
		want := &TerraDuckTelStep{
			Connection: "main", Workspace: TerraDuckTelWorkspace{Name: "net"}, Branch: "feat/x",
			Variables: map[string]string{"a": "b"}, SecretVariables: map[string]string{"s": "my_secret"}, Expect: TerraDuckTelExpectNoChanges,
		}
		if !reflect.DeepEqual(step.TerraDuckTel, want) || !step.AllowFailure {
			t.Errorf("step = %+v, %+v", step.TerraDuckTel, step.AllowFailure)
		}
	})
	t.Run("drift", func(t *testing.T) {
		step := mustParseTDT(t, `  - {name: drift, use: terraducktel-drift, group: site, connection: main, workspace: net, fail_on: drifted, max_age: 24h, allow_failure: true}`)
		want := &TerraDuckTelStep{
			Connection: "main", Workspace: TerraDuckTelWorkspace{Name: "net"}, FailOn: TerraDuckTelFailOnDrifted, MaxAge: 24 * time.Hour,
		}
		if !reflect.DeepEqual(step.TerraDuckTel, want) || !step.AllowFailure {
			t.Errorf("step = %+v", step.TerraDuckTel)
		}
	})
	t.Run("minimal plan and drift", func(t *testing.T) {
		for _, use := range []string{"terraducktel-plan", "terraducktel-drift"} {
			step := mustParseTDT(t, "  - {name: x, use: "+use+", group: site, connection: main, workspace: net}")
			if step.TerraDuckTel == nil || step.TerraDuckTel.Workspace.Name != "net" {
				t.Errorf("%s: step = %+v", use, step.TerraDuckTel)
			}
		}
	})
	t.Run("the uses are listed", func(t *testing.T) {
		for _, use := range []string{UseTerraDuckTelApply, UseTerraDuckTelPlan, UseTerraDuckTelDrift} {
			if !contains(Actions, use) || ActionNeedsVersion(use) || !IsTerraDuckTel(use) {
				t.Errorf("%s: in Actions %v, needs a version %v", use, contains(Actions, use), ActionNeedsVersion(use))
			}
		}
	})
}

func TestTerraDuckTelParseRejections(t *testing.T) {
	const plan = "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: net"
	const drift = "  - {name: x, use: terraducktel-drift, group: site, connection: main, workspace: net"
	var many, manyTags strings.Builder
	for i := 0; i < 51; i++ {
		if i > 0 {
			many.WriteString(", ")
		}
		many.WriteString("v" + strings.Repeat("a", i) + ": x")
	}
	for i := 0; i < 33; i++ {
		if i > 0 {
			manyTags.WriteString(", ")
		}
		manyTags.WriteString("k" + strings.Repeat("a", i+1) + ": x")
	}
	cases := []struct{ name, steps, fragment string }{
		{"apply without approve", tdtApplyBase + "workspace: net}", "terraducktel-apply needs approve: (groups and/or users) — a person approves between the plan and the apply"},
		{"approve with nothing in it", tdtApplyBase + "workspace: net, approve: {groups: [], users: []}}", "approve needs at least one group or user"},
		{"approve with an empty name", tdtApplyBase + `workspace: net, approve: {users: [""]}}`, "must not be empty"},
		{"approve with an unknown key", tdtApplyBase + "workspace: net, approve: {teams: [a]}}", `unknown field "teams"`},
		{"approve groups as text", tdtApplyBase + "workspace: net, approve: {groups: platform}}", "must be a list"},
		{"approve on plan", plan + ", approve: {groups: [a]}}", "approve is only allowed on terraducktel-apply"},
		{"approve on drift", drift + ", approve: {groups: [a]}}", "approve is only allowed on terraducktel-apply"},
		{"allow_destroy on plan", plan + ", allow_destroy: true}", "allow_destroy is only allowed on terraducktel-apply"},
		{"expect on apply", tdtApplyBase + "workspace: net, expect: no-changes, " + tdtApprove + "}", "expect is only allowed on terraducktel-plan"},
		{"unknown expect", plan + ", expect: changes}", "expect"},
		{"fail_on on plan", plan + ", fail_on: drifted}", "fail_on is only allowed on terraducktel-drift"},
		{"unknown fail_on", drift + ", fail_on: always}", "fail_on"},
		{"max_age on plan", plan + ", max_age: 1h}", "max_age is only allowed on terraducktel-drift"},
		{"bad max_age", drift + ", max_age: soon}", "max_age"},
		{"zero max_age", drift + ", max_age: 0s}", "max_age"},
		{"variables on drift", drift + ", variables: {a: b}}", "variables is only allowed on terraducktel-apply and terraducktel-plan"},
		{"branch on drift", drift + ", branch: main}", "branch is only allowed on terraducktel-apply and terraducktel-plan"},
		{"missing connection", "  - {name: x, use: terraducktel-plan, group: site, workspace: net}", `missing required field "connection"`},
		{"missing workspace", "  - {name: x, use: terraducktel-plan, group: site, connection: main}", `missing required field "workspace"`},
		{"connection in capitals", "  - {name: x, use: terraducktel-plan, group: site, connection: Main, workspace: net}", "connection"},
		{"connection with a placeholder", `  - {name: x, use: terraducktel-plan, group: site, connection: "{env}", workspace: net}`, "connection"},
		{"connection too long", "  - {name: x, use: terraducktel-plan, group: site, connection: a" + strings.Repeat("b", 63) + ", workspace: net}", "connection"},
		{"empty workspace", `  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: ""}`, "workspace must not be empty"},
		{"workspace list", "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: [a]}", "workspace must be"},
		{"workspace with name and tags", "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: {name: a, tags: {t: v}}}", `unknown field "name"`},
		{"workspace mapping without tags", "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: {}}", `missing required field "tags"`},
		{"no tags", "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: {tags: {}}}", "at least 1"},
		{"too many tags", "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: {tags: {" + manyTags.String() + "}}}", "at most 32"},
		{"bad tag key", "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: {tags: {\"-a\": v}}}", "tag key"},
		{"tag key given twice", "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: {tags: {Team: a, team: b}}}", "repeats tag"},
		{"long tag value", "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: {tags: {tt: " + strings.Repeat("x", 256) + "}}}", "at most 255"},
		{"bad placeholder in a tag value", `  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: {tags: {tt: "{env"}}}`, "unclosed"},
		{"bad placeholder in workspace", plan[:len(plan)-len("net")] + `"{env"}`, "unclosed"},
		{"bad placeholder in branch", plan + `, branch: "{env"}`, "unclosed"},
		{"too many variables", plan + ", variables: {" + many.String() + "}}", "at most 50"},
		{"bad variable name", plan + `, variables: {"1a": x}}`, "variable name"},
		{"long variable value", plan + ", variables: {a: " + strings.Repeat("x", 4097) + "}}", "at most 4096"},
		{"bad placeholder in variable", plan + `, variables: {a: "{env"}}`, "unclosed"},
		{"variable as list", plan + ", variables: [a]}", "mapping"},
		{"bad secret variable name", plan + ", secret_variables: {a-b: my_secret}}", "variable name"},
		{"bad secret name", plan + ", secret_variables: {a: My-Secret}}", "secret name"},
		{"placeholder in secret name", plan + `, secret_variables: {a: "{env}"}}`, "secret name"},
		{"too many secret variables", plan + ", secret_variables: {" + many.String() + "}}", "at most 50"},
		{"name in both", plan + ", variables: {a: x}, secret_variables: {a: my_secret}}", `"a" is set by both variables and secret_variables`},
		{"timeout on apply", tdtApplyBase + "workspace: net, timeout: 1h, " + tdtApprove + "}", "the waits come from the TerraDuckTel connection in Admin"},
		{"timeout on plan", plan + ", timeout: 1h}", "the waits come from the TerraDuckTel connection in Admin"},
		{"timeout on drift", drift + ", timeout: 1h}", "the waits come from the TerraDuckTel connection in Admin"},
		{"allow_failure on apply", tdtApplyBase + "workspace: net, allow_failure: true, " + tdtApprove + "}", "allow_failure is not allowed on terraducktel-apply steps"},
		{"retry on apply", tdtApplyBase + "workspace: net, retry: {attempts: 2}, " + tdtApprove + "}", "retry is not allowed on terraducktel-apply steps"},
		{"an output in a variable", plan + `, variables: {a: "{steps.b.c}"}}`, "cannot be used in variables"},
		{"connection on verify", "  - {name: v, use: verify, group: site, connection: main}", "connection is only allowed on terraducktel-apply and terraducktel-plan and terraducktel-drift"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseTDT(t, tc.steps)
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestTerraDuckTelAtTheLimitsIsAccepted(t *testing.T) {
	var vars, tags strings.Builder
	for i := 0; i < 50; i++ {
		if i > 0 {
			vars.WriteString(", ")
		}
		vars.WriteString("v" + strings.Repeat("a", i) + ": x")
	}
	for i := 0; i < 32; i++ {
		if i > 0 {
			tags.WriteString(", ")
		}
		tags.WriteString("k" + strings.Repeat("a", i+1) + ": x")
	}
	mustParseTDT(t, "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: {tags: {"+tags.String()+"}}, variables: {"+vars.String()+"}}")
	mustParseTDT(t, "  - {name: x, use: terraducktel-plan, group: site, connection: a"+strings.Repeat("b", 62)+
		", workspace: {tags: {"+strings.Repeat("k", 64)+": "+strings.Repeat("v", 255)+"}}, variables: {big: "+strings.Repeat("x", 4096)+"}}")
}

func TestTerraDuckTelExpandsItsPlaceholders(t *testing.T) {
	step := mustParseTDT(t, tdtApplyBase+`workspace: {tags: {team: payments, env: "{env}"}}, branch: "release/{env}", variables: {image: "{service}:{version}", plain: x}, `+tdtApprove+"}")
	if !step.UsesPlaceholder("version") || !step.UsesPlaceholder("env") || !step.UsesPlaceholder("service") {
		t.Fatalf("placeholders = %v", step.Placeholders())
	}
	expanded, err := step.Expand(map[string]string{"env": "prod", "service": "site", "version": "v1.2.3"})
	if err != nil {
		t.Fatal(err)
	}
	got := expanded.TerraDuckTel
	if got.Workspace.Tags["env"] != "prod" || got.Workspace.Tags["team"] != "payments" || got.Branch != "release/prod" ||
		got.Variables["image"] != "site:v1.2.3" || got.Variables["plain"] != "x" {
		t.Errorf("expanded = %+v", got)
	}
	// The step it came from is untouched: Expand copies the maps.
	if step.TerraDuckTel.Workspace.Tags["env"] != "{env}" || step.TerraDuckTel.Variables["image"] != "{service}:{version}" || step.TerraDuckTel.Branch != "release/{env}" {
		t.Errorf("Expand changed the step: %+v", step.TerraDuckTel)
	}
	byName := mustParseTDT(t, "  - {name: x, use: terraducktel-drift, group: site, connection: main, workspace: \"net-{env}\"}")
	expanded, err = byName.Expand(map[string]string{"env": "dev"})
	if err != nil || expanded.TerraDuckTel.Workspace.Name != "net-dev" {
		t.Errorf("expanded = %+v, %v", expanded.TerraDuckTel, err)
	}
	if _, err := step.Expand(map[string]string{"env": "prod"}); err == nil {
		t.Error("an unknown placeholder must fail the expansion")
	}
}

func TestTerraDuckTelIsCheckedOnceFilledIn(t *testing.T) {
	base := func() Step {
		return Step{Use: UseTerraDuckTelPlan, TerraDuckTel: &TerraDuckTelStep{Connection: "main", Workspace: TerraDuckTelWorkspace{Name: "net"}}}
	}
	if problems := base().CheckExpanded(); len(problems) != 0 {
		t.Fatalf("a good step: %v", problems)
	}
	cases := []struct {
		name     string
		change   func(*TerraDuckTelStep)
		fragment string
	}{
		{"empty workspace", func(s *TerraDuckTelStep) { s.Workspace.Name = "" }, "workspace is empty once the placeholders are filled in"},
		{"control character in workspace", func(s *TerraDuckTelStep) { s.Workspace.Name = "a\nb" }, "workspace has a control character"},
		{"long tag value", func(s *TerraDuckTelStep) {
			s.Workspace = TerraDuckTelWorkspace{Tags: map[string]string{"tt": strings.Repeat("x", 256)}}
		}, "at most 255"},
		{"branch", func(s *TerraDuckTelStep) { s.Branch = "a b" }, "branch"},
		{"long variable", func(s *TerraDuckTelStep) { s.Variables = map[string]string{"a": strings.Repeat("x", 4097)} }, "variable a is 4097 characters once the placeholders are filled in, at most 4096"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := base()
			tc.change(step.TerraDuckTel)
			if text := strings.Join(step.CheckExpanded(), "; "); !strings.Contains(text, tc.fragment) {
				t.Errorf("problems = %q, want %q", text, tc.fragment)
			}
		})
	}
}

func TestTerraDuckTelOutputs(t *testing.T) {
	want := map[string][]string{
		UseTerraDuckTelApply: {"run_id", "run_url", "workspace_id", "add", "change", "destroy"},
		UseTerraDuckTelPlan:  {"run_id", "run_url", "workspace_id", "add", "change", "destroy"},
		UseTerraDuckTelDrift: {"workspace_id", "drifted", "detected_at"},
	}
	for use, names := range want {
		if got := FixedOutputs(use, ""); !slices.Equal(got, names) {
			t.Errorf("%s outputs = %v, want %v", use, got, names)
		}
	}
	steps := "  - {name: plan, use: terraducktel-plan, group: site, connection: main, workspace: net}\n" +
		"  - {name: say, use: slack-message, group: site, channel: \"#ops\", text: \"{steps.plan.add} to add\", needs: [plan]}"
	inv := genericInventory(t, apiService, siteService)
	job, problems := parseTDT(t, steps)
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Errorf("a later step reads an output: %v", problems)
	}
	job, _ = parseTDT(t, strings.Replace(steps, "steps.plan.add", "steps.plan.nope", 1))
	expectProblem(t, ValidateJob(job, inv), `has no output "nope"`)
}

func TestTerraDuckTelLock(t *testing.T) {
	byName := mustParseTDT(t, tdtApplyBase+"workspace: net-prod, "+tdtApprove+"}")
	byTags := mustParseTDT(t, tdtApplyBase+`workspace: {tags: {Team: payments, env: prod, any: ""}}, `+tdtApprove+"}")
	plan := mustParseTDT(t, "  - {name: x, use: terraducktel-plan, group: site, connection: main, workspace: net}")
	drift := mustParseTDT(t, "  - {name: x, use: terraducktel-drift, group: site, connection: main, workspace: net}")
	for _, tc := range []struct {
		name string
		step Step
		want string
	}{
		{"apply by name", byName, "terraducktel:main:name=net-prod"},
		{"apply by tags, sorted and lower-cased", byTags, "terraducktel:main:tags=any=,env=prod,team=payments"},
		{"plan takes none", plan, ""},
		{"drift takes none", drift, ""},
		{"another kind of step", Step{Use: "verify"}, ""},
	} {
		if got := tc.step.TerraDuckTelLock(); got != tc.want {
			t.Errorf("%s: lock = %q, want %q", tc.name, got, tc.want)
		}
	}
	filled := mustParseTDT(t, tdtApplyBase+`workspace: "net-{env}", `+tdtApprove+"}")
	expanded, err := filled.Expand(map[string]string{"env": "dev"})
	if err != nil || expanded.TerraDuckTelLock() != "terraducktel:main:name=net-dev" {
		t.Errorf("lock of the expanded step = %q, %v", expanded.TerraDuckTelLock(), err)
	}
}
