package spec

import (
	"fmt"
	"strings"
	"testing"
)

// blockedJob is a job with the given text after the ordinary steps.
func blockedJob(blocks string) string {
	return jobYAML(siteGroup, "  - {name: verify-site, use: verify, group: site, url: \"https://x\"}\n") + blocks
}

func TestOnSuccessAndAlwaysParseAndAreMarked(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(blockedJob(`on_failure:
  steps:
    - {name: undo, use: ecs-restart, group: site}
on_success:
  steps:
    - name: tell-team
      use: slack-message
      group: site
      channel: "#deploys"
      text: "{service} {version} is live in {env}"
    - {name: tag, use: verify, group: site, url: "https://x", needs: [tell-team], when: '{label} == "prod"', retry: {attempts: 2}}
always:
  steps:
    - {name: start-cron-again, use: events-rule, group: site, do: enable}
`)))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if job.OnSuccess == nil || len(job.OnSuccess.Steps) != 2 || job.Always == nil || len(job.Always.Steps) != 1 {
		t.Fatalf("on_success = %+v, always = %+v", job.OnSuccess, job.Always)
	}
	for _, step := range job.OnSuccess.Steps {
		if step.Phase() != PhaseOnSuccess || !step.OnSuccess || step.OnFailure || step.Always {
			t.Errorf("step %q is in phase %q", step.Name, step.Phase())
		}
	}
	if got := job.Always.Steps[0]; got.Phase() != PhaseAlways || !got.Always {
		t.Errorf("always step is in phase %q", got.Phase())
	}
	if got := job.FailureSteps()[0].Phase(); got != PhaseOnFailure {
		t.Errorf("failure step is in phase %q", got)
	}
	if got := job.Steps[0].Phase(); got != PhaseRun {
		t.Errorf("ordinary step is in phase %q", got)
	}
	if job.OnSuccess.Steps[1].Retry == nil || job.OnSuccess.Steps[1].When == "" {
		t.Error("retry and when must work in an on_success step")
	}
	var names []string
	for _, step := range job.AllSteps() {
		names = append(names, step.Name)
	}
	if got := strings.Join(names, ","); got != "verify-site,undo,tell-team,tag,start-cron-again" {
		t.Errorf("AllSteps = %s", got)
	}
	if step, ok := job.Step("start-cron-again"); !ok || !step.Always {
		t.Errorf("Step must find an always step by name, got %+v %v", step, ok)
	}
	if got := len(job.StepsOfPhase(PhaseOnSuccess)); got != 2 {
		t.Errorf("StepsOfPhase(on_success) = %d steps", got)
	}
}

func TestOnSuccessAndAlwaysRefusals(t *testing.T) {
	for _, block := range []string{"on_success", "always"} {
		var eleven strings.Builder
		eleven.WriteString("  steps:\n")
		for i := range 11 {
			fmt.Fprintf(&eleven, "    - {name: s%d, use: verify, group: site, url: \"https://x\"}\n", i)
		}
		cases := []struct{ name, body, fragment string }{
			{"empty block", "  {}\n", block + " must set steps"},
			{"restore is not theirs", "  restore: true\n", `unknown field "restore" in ` + block},
			{"not a mapping", "  - a\n", block + " must be a mapping"},
			{"empty steps", "  steps: []\n", block + ".steps must not be empty"},
			{"more than ten steps", eleven.String(), fmt.Sprintf("%s.steps has 11 entries, at most 10 are allowed", block)},
			{"include", "  steps:\n    - {include: steps/x.yaml, as: x}\n", "include is not allowed in " + block + ".steps"},
			{"a step problem is still reported", "  steps:\n    - {name: x, use: verify, group: site, bogus: 1}\n", `unknown field "bogus"`},
		}
		for _, forbidden := range OnFailureForbiddenActions {
			cases = append(cases, struct{ name, body, fragment string }{
				forbidden, "  steps:\n    - {name: x, use: " + forbidden + ", group: site, from: out, to: \"s3://b/k/\"}\n",
				fmt.Sprintf("step %q uses %s, which %s.steps does not allow", "x", forbidden, block)})
		}
		for _, tc := range cases {
			t.Run(block+"/"+tc.name, func(t *testing.T) {
				_, problems := ParseJob("jobs/frontend.yaml", []byte(blockedJob(block+":\n"+tc.body)))
				expectProblem(t, problems, tc.fragment)
			})
		}
	}
}

// phasedJob is a job with one step in each block, and the second step of
// on_success waiting for the first.
func phasedValidation(t *testing.T, mutate func(*Job)) Problems {
	t.Helper()
	job, problems := ParseJob("jobs/frontend.yaml", []byte(blockedJob(`on_failure:
  steps:
    - {name: undo, use: verify, group: site, url: "https://x"}
on_success:
  steps:
    - {name: first, use: verify, group: site, url: "https://x"}
    - {name: second, use: verify, group: site, url: "https://x", needs: [first]}
always:
  steps:
    - {name: last, use: verify, group: site, url: "https://x"}
`)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	mutate(&job)
	return ValidateJob(job, genericInventory(t, apiService, siteService))
}

func TestValidateOnSuccessAndAlwaysRefusals(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*Job)
		fragment string
	}{
		{"name used by an ordinary step", func(j *Job) { j.OnSuccess.Steps[0].Name = "verify-site" }, `step "verify-site" is defined more than once`},
		{"name used in two blocks", func(j *Job) { j.Always.Steps[0].Name = "first" }, `step "first" is defined more than once`},
		{"name used by a failure step", func(j *Job) { j.Always.Steps[0].Name = "undo" }, `step "undo" is defined more than once`},
		{"on_success needs an ordinary step", func(j *Job) {
			j.OnSuccess.Steps[0].Needs = []Need{{Step: "verify-site", Scope: "step", Line: 7}}
		}, `step "first" needs "verify-site", which is not a step of on_success.steps`},
		{"always needs an on_success step", func(j *Job) {
			j.Always.Steps[0].Needs = []Need{{Step: "first", Scope: "step", Line: 7}}
		}, `step "last" needs "first", which is not a step of always.steps`},
		{"on_success needs an on_failure step", func(j *Job) {
			j.OnSuccess.Steps[0].Needs = []Need{{Step: "undo", Scope: "step", Line: 7}}
		}, `step "first" needs "undo", which is not a step of on_success.steps`},
		{"on_failure needs an always step", func(j *Job) {
			j.OnFailure.Steps[0].Needs = []Need{{Step: "last", Scope: "step", Line: 7}}
		}, `step "undo" needs "last", which is not a step of on_failure.steps`},
		{"an ordinary step needs an on_success step", func(j *Job) {
			j.Steps[0].Needs = []Need{{Step: "first", Scope: "step", Line: 7}}
		}, `step "verify-site" needs "first", which is a step of on_success.steps: ordinary steps cannot wait for them`},
		{"an ordinary step needs an always step", func(j *Job) {
			j.Steps[0].Needs = []Need{{Step: "last", Scope: "step", Line: 7}}
		}, `step "verify-site" needs "last", which is a step of always.steps: ordinary steps cannot wait for them`},
		{"need on an unknown step", func(j *Job) {
			j.Always.Steps[0].Needs = []Need{{Step: "ghost", Scope: "step", Line: 7}}
		}, `step "last" needs "ghost", which is not a step of always.steps`},
		{"cycle", func(j *Job) {
			j.OnSuccess.Steps[0].Needs = []Need{{Step: "second", Scope: "step", Line: 7}}
		}, "steps form a dependency cycle"},
		{"unknown group", func(j *Job) { j.Always.Steps[0].Group = "ghost" }, `step "last" uses group "ghost", which is not defined`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expectProblem(t, phasedValidation(t, tc.mutate), tc.fragment)
		})
	}
}

// phasedWithInputs is a job with inputs whose on_success and always steps use
// {input.x}.
func phasedWithInputs(block, step string) string {
	return withInputs("  reason: {type: text, required: true}\n", siteGroup, "  - {name: verify-site, use: verify, group: site, url: \"https://x\"}\n") +
		block + ":\n  steps:\n" + step
}

func TestEveryPhaseBlockAllowsRunTaskAndTheRest(t *testing.T) {
	// on_failure is two jobs, because it takes at most 10 steps.
	cases := []struct{ name, job string }{
		{"on_failure", onFailureJob(`  steps:
    - {name: a, use: ecs-run-task, group: site, command: [x]}
    - {name: b, use: ecs-restart, group: site}
    - {name: c, use: ecs-scale, group: site, desired: 1}
    - {name: d, use: ec2-action, group: site, do: start}
    - {name: j, use: ssm-command, group: site, command: x}
    - {name: e, use: asg-action, group: site, do: start}
    - {name: f, use: lambda-invoke, group: site}
    - {name: i, use: cf-origin, group: site, distribution: "arn:aws:cloudfront::111111111111:distribution/E1", behaviour: "/app/*", origin: green}
    - {name: h, use: github-workflow, group: site, repo: example-org/e2e, workflow: smoke.yml}
    - {name: g, use: cf-invalidation, group: site, distribution: "arn:aws:cloudfront::111111111111:distribution/E1", paths: ["/*"]}
`)},
		{"on_failure with rds-action", onFailureJob(`  steps:
    - {name: k, use: rds-action, group: site, do: stop}
`)},
	}
	for _, block := range []string{"on_success", "always"} {
		cases = append(cases, struct{ name, job string }{block, blockedJob(block + `:
  steps:
    - {name: a, use: ecs-run-task, group: site, command: [x]}
    - {name: b, use: ecs-restart, group: site}
    - {name: c, use: ecs-scale, group: site, desired: 1}
    - {name: d, use: ec2-action, group: site, do: start}
    - {name: j, use: ssm-command, group: site, command: x}
    - {name: e, use: lambda-invoke, group: site}
    - {name: f, use: github-workflow, group: site, repo: example-org/e2e, workflow: smoke.yml}
    - {name: g, use: cf-invalidation, group: site, distribution: "arn:aws:cloudfront::111111111111:distribution/E1", paths: ["/*"]}
    - {name: h, use: rds-action, group: site, do: stop}
`)})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, problems := ParseJob("jobs/frontend.yaml", []byte(tc.job)); len(problems) > 0 {
				t.Fatalf("problems: %v", problems)
			}
		})
	}
}

func TestInputsAreCheckedInEveryPhase(t *testing.T) {
	for _, block := range []string{"on_failure", "on_success", "always"} {
		t.Run(block+"/undeclared", func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(phasedWithInputs(block,
				`    - {name: tell, use: slack-message, group: site, channel: "#x", text: "done: {input.nope}"}`+"\n")))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			expectProblem(t, ValidateJob(job, genericInventory(t, apiService, siteService)), `step "tell": {input.nope} is not an input of this job`)
		})
		t.Run(block+"/declared", func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(phasedWithInputs(block,
				`    - {name: tell, use: slack-message, group: site, channel: "#x", text: "done: {input.reason}"}`+"\n")))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			if problems := ValidateJob(job, genericInventory(t, apiService, siteService)); len(problems) > 0 {
				t.Fatalf("problems: %v", problems)
			}
		})
		t.Run(block+"/sample values", func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(phasedWithInputs(block,
				`    - {name: put, use: s3-action, group: site, do: put, from: workspace/a, to: "s3://b/{input.reason}"}`+"\n")))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			expectProblem(t, ValidateJob(job, genericInventory(t, apiService, siteService)), "once the placeholders are filled in")
		})
	}
}

// A step reads an output only of a step it waits for, and a step waits only for
// steps of its own block, so a step of a later phase never reads the output of
// an ordinary step: whether that step ran is not known when the plan is checked.
func TestOutputsAreReadOnlyWithinOnePhase(t *testing.T) {
	const run = `  - {name: build, use: run-code, group: site, image: "node:22.11-slim", code: "echo bundle=1 >> $YUMDRAKE_OUTPUTS", outputs: [bundle]}` + "\n"
	const produce = `    - {name: build, use: run-code, group: site, image: "node:22.11-slim", code: "echo bundle=1 >> $YUMDRAKE_OUTPUTS", outputs: [bundle]}` + "\n"
	const read = `    - {name: tell, use: slack-message, group: site, channel: "#x", text: "built {steps.build.bundle}", needs: [build]}` + "\n"
	validate := func(t *testing.T, text string) Problems {
		t.Helper()
		job, problems := ParseJob("jobs/frontend.yaml", []byte(text))
		if len(problems) > 0 {
			t.Fatalf("parse: %v", problems)
		}
		return ValidateJob(job, genericInventory(t, apiService, siteService))
	}
	for _, block := range []string{"on_failure", "on_success", "always"} {
		t.Run(block+"/same block", func(t *testing.T) {
			if problems := validate(t, jobYAML(siteGroup, "  - {name: a, use: verify, group: site, url: \"https://x\"}\n")+block+":\n  steps:\n"+produce+read); len(problems) > 0 {
				t.Fatalf("problems: %v", problems)
			}
		})
		t.Run(block+"/reader without the need", func(t *testing.T) {
			text := jobYAML(siteGroup, "  - {name: a, use: verify, group: site, url: \"https://x\"}\n") + block + ":\n  steps:\n" + produce +
				strings.Replace(read, ", needs: [build]", "", 1)
			expectProblem(t, validate(t, text), `step "tell" uses {steps.build.bundle}, but does not need step "build"`)
		})
		t.Run(block+"/an ordinary step's output", func(t *testing.T) {
			text := jobYAML(siteGroup, run) + block + ":\n  steps:\n" + read
			expectProblem(t, validate(t, text), `step "tell" needs "build", which is not a step of `+block+`.steps`)
		})
		t.Run(block+"/an ordinary step's output without a need", func(t *testing.T) {
			text := jobYAML(siteGroup, run) + block + ":\n  steps:\n" + strings.Replace(read, ", needs: [build]", "", 1)
			expectProblem(t, validate(t, text), `step "tell" uses {steps.build.bundle}, but step "build" is not a step of `+block+`.steps and may not have run when the run `+map[string]string{"on_failure": "fails", "on_success": "reaches it", "always": "reaches it"}[block])
		})
	}
}

// Every pair of blocks: a step reads only outputs of its own block, with a
// wording that names the blocks, and the block is checked before the outputs the
// producer declares (so a producer without the output gets the block message).
func TestOutputReadsAcrossEveryPairOfBlocksAreRefused(t *testing.T) {
	blocks := []string{"steps", "on_failure", "on_success", "always"}
	step := func(name, code string, needs bool) string {
		line := `{name: ` + name + `, use: run-code, group: site, image: "node:22.11-slim", code: "` + code + `", outputs: [bundle]`
		if needs {
			line += `, needs: [build]`
		}
		return "    - " + line + "}\n"
	}
	producer := step("build", "echo bundle=1 >> $YUMDRAKE_OUTPUTS", false)
	for _, from := range blocks {
		for _, to := range blocks {
			if from == to {
				continue
			}
			t.Run(from+" to "+to, func(t *testing.T) {
				reader := `    - {name: tell, use: slack-message, group: site, channel: "#x", text: "built {steps.build.bundle}"}` + "\n"
				ordinary := func(block, body string) string {
					if block == "steps" {
						return strings.ReplaceAll(body, "    - {", "  - {")
					}
					return ""
				}
				blockText := func(block, body string) string {
					if block == "steps" {
						return ""
					}
					return block + ":\n  steps:\n" + body
				}
				ordinaryBody := "  - {name: a, use: verify, group: site, url: \"https://x\"}\n" + ordinary(from, producer) + ordinary(to, reader)
				text := jobYAML(siteGroup, ordinaryBody) + blockText(from, producer) + blockText(to, reader)
				job, problems := ParseJob("jobs/frontend.yaml", []byte(text))
				if len(problems) > 0 {
					t.Fatalf("parse: %v", problems)
				}
				var want string
				switch {
				case to == "on_failure":
					want = `but step "build" is not a step of on_failure.steps and may not have run when the run fails`
				case from == "on_failure":
					want = `but step "build" is a step of on_failure.steps, which runs only after the run failed`
				case to != "steps":
					want = `but step "build" is not a step of ` + to + `.steps and may not have run when the run reaches it`
				default:
					want = `but step "build" is a step of ` + from + `.steps, which runs only after the ordinary steps`
				}
				expectProblem(t, ValidateJob(job, genericInventory(t, apiService, siteService)), want)
			})
		}
	}
}

// The block of the producer is reported before whether it declares the output.
func TestTheBlockIsCheckedBeforeTheOutputTheProducerDeclares(t *testing.T) {
	text := jobYAML(siteGroup, `  - {name: build, use: run-code, group: site, image: "node:22.11-slim", code: "true"}`+"\n") +
		"on_success:\n  steps:\n" + `    - {name: tell, use: slack-message, group: site, channel: "#x", text: "built {steps.build.bundle}"}` + "\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(text))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	got := ValidateJob(job, genericInventory(t, apiService, siteService))
	expectProblem(t, got, `but step "build" is not a step of on_success.steps and may not have run when the run reaches it`)
	for _, p := range got {
		if strings.Contains(p.Message, "declares no output") {
			t.Errorf("unexpected: %v", p)
		}
	}
}
