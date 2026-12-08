package spec

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const checkoutProducer = `  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: "{version}", to: app}
`

func TestTheTableOfFixedOutputs(t *testing.T) {
	want := map[string][]string{
		"lambda-deploy":   {"version", "code_sha256"},
		"lambda-invoke":   {"status", "result"},
		"ecs-run-task":    {"task_id", "exit_code"},
		"ecs-deploy":      {"task_definition", "image_digest"},
		"s3-publish":      {"location"},
		"ecr-promote":     {"image_digest"},
		"git-checkout":    {"commit"},
		"github-workflow": {"run_url", "conclusion"},
		"http-request":    {"status", "result"},
		"rds-action":      {"snapshot"},
		"ssm-command":     {"command_id", "instances"},
	}
	for use, names := range want {
		if got := FixedOutputs(use, ""); !slices.Equal(got, names) {
			t.Errorf("FixedOutputs(%q) = %v, want %v", use, got, names)
		}
	}
	for _, use := range []string{"run-code", "verify", "slack-message", "ec2-action", "asg-action", "events-rule", "s3-action", "cf-invalidation", "ecs-restart", "ecs-scale", "copy-config", "nope"} {
		if got := FixedOutputs(use, ""); len(got) != 0 {
			t.Errorf("FixedOutputs(%q) = %v, want none", use, got)
		}
	}
	for use, names := range fixedOutputs {
		for _, name := range names {
			if !validPlaceholderName(name) || len(name) > maxVarNameLength || len(name) == 0 {
				t.Errorf("%s output %q is not a valid output name", use, name)
			}
		}
	}
}

// An action may give an output for only some of its do values: rds-action gives
// one for do: snapshot and none for the others. do "" asks for the whole row.
func TestFixedOutputsKnowTheDoOfTheStep(t *testing.T) {
	cases := []struct {
		use, do string
		want    []string
	}{
		{"rds-action", "", []string{"snapshot"}},
		{"rds-action", "snapshot", []string{"snapshot"}},
		{"rds-action", "stop", nil},
		{"rds-action", "start", nil},
		{"rds-action", "reboot", nil},
		{"lambda-deploy", "", []string{"version", "code_sha256"}},
		{"lambda-deploy", "anything", []string{"version", "code_sha256"}},
		{"ec2-action", "stop", nil},
	}
	for _, tc := range cases {
		if got := FixedOutputs(tc.use, tc.do); !slices.Equal(got, tc.want) {
			t.Errorf("FixedOutputs(%q, %q) = %v, want %v", tc.use, tc.do, got, tc.want)
		}
	}
	if got := (Step{Use: "rds-action", Do: "stop"}).OutputNames(); len(got) != 0 {
		t.Errorf("OutputNames of do: stop = %v, want none", got)
	}
	if got := (Step{Use: "rds-action", Do: "snapshot"}).OutputNames(); !slices.Equal(got, []string{"snapshot"}) {
		t.Errorf("OutputNames of do: snapshot = %v", got)
	}
}

const databaseGroup = "  databases:\n    services: [orders]\n"

func TestAnRDSSnapshotOutputIsReadOnlyForDoSnapshot(t *testing.T) {
	inv := genericInventory(t, apiService, siteService, databaseService)
	const reader = `  - {name: tell, use: slack-message, group: databases, channel: "#deploys", text: "taken {steps.snap.snapshot}", needs: [snap]}` + "\n"
	cases := []struct{ name, producer, fragment string }{
		{"do snapshot is readable", `  - {name: snap, use: rds-action, do: snapshot, group: databases}` + "\n", ""},
		{"do stop has no outputs", `  - {name: snap, use: rds-action, do: stop, group: databases}` + "\n",
			`step "snap" (rds-action, do: stop) has no outputs; do: snapshot has: snapshot`},
		{"do reboot has no outputs", `  - {name: snap, use: rds-action, do: reboot, group: databases}` + "\n",
			`step "snap" (rds-action, do: reboot) has no outputs; do: snapshot has: snapshot`},
		{"a misspelled name of do snapshot", `  - {name: snap, use: rds-action, do: snapshot, group: databases}` + "\n",
			`step "snap" (rds-action) has no output "snapshots"; it has: snapshot`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := reader
			if strings.Contains(tc.name, "misspelled") {
				text = strings.Replace(reader, "snap.snapshot", "snap.snapshots", 1)
			}
			job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(databaseGroup, tc.producer+text)))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want no problem, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestAnActionOutputIsReadLikeARunCodeOutput(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	const reader = `  - {name: tell, use: slack-message, group: site, channel: "#deploys", text: "at {steps.co.commit}", needs: [co]}` + "\n"
	cases := []struct {
		name, steps, fragment string // fragment "" means valid
	}{
		{"a fixed output", checkoutProducer + reader, ""},
		{"a misspelled name lists the action's outputs", checkoutProducer + strings.Replace(reader, "co.commit", "co.comit", 1), `step "co" (git-checkout) has no output "comit"; it has: commit`},
		{"a name of another action", checkoutProducer + strings.Replace(reader, "co.commit", "co.version", 1), `step "co" (git-checkout) has no output "version"; it has: commit`},
		{"an action with several outputs", `  - {name: co, use: github-workflow, group: site, repo: example-org/e2e, workflow: smoke.yaml, ref: main}` + "\n" + strings.Replace(reader, "co.commit", "co.nope", 1), `step "co" (github-workflow) has no output "nope"; it has: run_url, conclusion`},
		{"cf-origin has none", originStep("") + "\n" + strings.Replace(reader, "steps.co.commit", "steps.switch.x", 1), `step "switch" (cf-origin) has no outputs`},
		{"log-check has none", `  - {name: co, use: log-check, group: site, pattern: ERROR, watch: 1m}` + "\n" + reader, `step "co" (log-check) has no outputs`},
		{"an action with none", `  - {name: co, use: verify, group: site, url: "http://example.com"}` + "\n" + reader, `step "co" (verify) has no outputs`},
		{"the producer must still be needed", checkoutProducer + strings.Replace(reader, ", needs: [co]", "", 1), `step "tell" uses {steps.co.commit}, but does not need step "co"`},
		{"run-code keeps its wording", `  - {name: co, use: run-code, group: site, image: "node:22.11-slim", code: x}` + "\n" + reader, `step "co" declares no output "commit"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, tc.steps)))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want no problem, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestOutputsCannotBeDeclaredOnAnotherAction(t *testing.T) {
	step := `  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: app, outputs: [commit]}` + "\n"
	_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, step)))
	expectProblem(t, problems, "outputs")
}

// A step that reads the output of a fixed-output action is refused in every
// field that shapes the plan, as it is for a run-code producer.
func TestAFixedOutputCannotShapeThePlanEither(t *testing.T) {
	for _, step := range []string{
		`  - {name: tell, use: slack-message, group: site, channel: "#{steps.co.commit}", text: x, needs: [co]}`,
		`  - {name: tell, use: git-checkout, group: site, repo: a/b, ref: "{steps.co.commit}", to: app, needs: [co]}`,
		`  - {name: tell, use: ecr-promote, group: site, from: a, tag: "{steps.co.commit}", needs: [co]}`,
		`  - {name: tell, use: s3-publish, group: site, from: out, to: "s3://b/{steps.co.commit}/", needs: [co]}`,
		`  - {name: tell, use: verify, group: site, url: "http://x/{steps.co.commit}", needs: [co]}`,
		`  - {name: tell, use: ecs-restart, group: site, needs: [co], when: '{steps.co.commit} == "a"'}`,
		`  - {name: tell, use: lambda-invoke, group: site, qualifier: "{steps.co.commit}", needs: [co]}`,
	} {
		_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, checkoutProducer+step+"\n")))
		expectProblem(t, problems, "{steps.co.commit} cannot be used in")
	}
}

// The reference documents the outputs of each action in one table whose rows
// are checked against fixedOutputs, so the two cannot drift apart.
func TestTheDocsListEveryFixedOutput(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "Yumdrake Docs", "yaml-reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	rows := map[string]string{}
	row := regexp.MustCompile("(?m)^\\| `([a-z0-9-]+)` \\| ((?:`[a-z0-9_]+`(?:, )?)+) \\|")
	for _, match := range row.FindAllStringSubmatch(string(doc), -1) {
		rows[match[1]] = match[2]
	}
	for use, names := range fixedOutputs {
		listed := rows[use]
		if listed == "" {
			t.Errorf("the reference has no row for the outputs of %s", use)
			continue
		}
		var want []string
		for _, name := range names {
			want = append(want, "`"+name+"`")
		}
		if listed != strings.Join(want, ", ") {
			t.Errorf("the reference lists %s for %s, the table has %s", listed, use, strings.Join(want, ", "))
		}
	}
	for use := range rows {
		if _, ok := fixedOutputs[use]; !ok {
			t.Errorf("the reference lists outputs of %s, which the table does not have", use)
		}
	}
}

func TestOnlyWhatComesFromOutsideIsCheckedForSecrets(t *testing.T) {
	for use, names := range fixedOutputs {
		for _, name := range names {
			want := (use == "lambda-invoke" || use == "http-request") && name == "result"
			if got := OutsideOutput(use, name); got != want {
				t.Errorf("OutsideOutput(%q, %q) = %v, want %v", use, name, got, want)
			}
		}
	}
	if OutsideOutput("lambda-invoke", "nope") || OutsideOutput("verify", "result") {
		t.Error("a name the action does not have is not an output")
	}
}

// A failure step is a step like any other, with the same reading rules, but it
// can only read what runs when it does: another failure step it needs.
func TestOutputsAndTheOnFailureBlock(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	const (
		ordinary = `  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: app}` + "\n"
		failCo   = `    - {name: fco, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: app}` + "\n"
	)
	tell := func(from, needs string) string {
		return `    - {name: tell-oncall, use: slack-message, group: site, channel: "#oncall", text: "at {steps.` + from + `.commit}"` + needs + `}` + "\n"
	}
	cases := []struct {
		name, steps, block, fragment string // fragment "" means valid
	}{
		{"a failure step reads a failure step it needs", ordinary, "  steps:\n" + failCo + tell("fco", ", needs: [fco]"), ""},
		{"a failure step cannot read an ordinary step", ordinary, "  steps:\n" + tell("co", ""),
			`step "tell-oncall" uses {steps.co.commit}, but step "co" is not a step of on_failure.steps and may not have run when the run fails`},
		{"a failure step cannot need an ordinary step to read it either", ordinary, "  steps:\n" + tell("co", ", needs: [co]"),
			`may not have run when the run fails`},
		{"an ordinary step cannot read a failure step", `  - {name: tell, use: slack-message, group: site, channel: "#deploys", text: "{steps.fco.commit}", needs: [fco]}` + "\n",
			"  steps:\n" + failCo, `step "fco" is a step of on_failure.steps, which runs only after the run failed`},
		{"a failure step still needs the producer", ordinary, "  steps:\n" + failCo + tell("fco", ""), `step "tell-oncall" uses {steps.fco.commit}, but does not need step "fco"`},
		{"a misspelt name of a failure producer lists the names", ordinary, "  steps:\n" + failCo + tell("fco", ", needs: [fco]")[:0] + strings.Replace(tell("fco", ", needs: [fco]"), "fco.commit", "fco.comit", 1),
			`step "fco" (git-checkout) has no output "comit"; it has: commit`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := jobYAML(siteGroup, tc.steps) + "on_failure:\n" + tc.block
			job, problems := ParseJob("jobs/frontend.yaml", []byte(text))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("want no problem, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}
