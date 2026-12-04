package spec

import (
	"os"
	"strings"
	"testing"
	"time"
)

const runJobStep = `  - name: frontends
    use: run-job
    job: deploy-frontends
    versions: same
    inputs: {clear_cdn: "true", where: "{env}"}
    when: '{label} == "prod"'
    timeout: 3h
    needs: [build]
  - {name: build, use: verify, group: site, url: "https://example.org"}
`

func TestRunJobStepParsesWithoutGroup(t *testing.T) {
	job, problems := ParseJob("jobs/release.yaml", []byte(jobYAML(siteGroup, runJobStep)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, ok := job.Step("frontends")
	if !ok || step.Use != "run-job" || step.Job != "deploy-frontends" || step.Versions != "same" || step.Group != "" {
		t.Fatalf("step = %+v", step)
	}
	if step.Inputs["clear_cdn"] != "true" || step.Inputs["where"] != "{env}" || step.Timeout != 3*time.Hour {
		t.Errorf("step = %+v", step)
	}
	if got := (Step{}).EffectiveRunJobTimeout(); got != 2*time.Hour {
		t.Errorf("default timeout = %v", got)
	}
	if !RunsOnOrchestrator("run-job") {
		t.Error("the orchestrator carries out run-job")
	}
	if class, err := step.ChangeClass(); err != nil || class != ChangesNoAccount {
		t.Errorf("change class = %q, %v", class, err)
	}
	if problems := ValidateJob(job, genericInventory(t, apiService, siteService)); len(problems) > 0 {
		t.Errorf("a group-less run-job step is valid: %v", problems)
	}
}

func TestRunJobStepMappingVersions(t *testing.T) {
	steps := "  - {name: frontends, use: run-job, job: deploy-frontends, versions: {web: \"{input.web_version}\"}}\n"
	job, problems := ParseJob("jobs/release.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step, _ := job.Step("frontends")
	if step.GroupVersions["web"] != "{input.web_version}" || step.Versions != "" {
		t.Errorf("versions = %q / %v", step.Versions, step.GroupVersions)
	}
}

func TestRunJobStepRefusals(t *testing.T) {
	cases := map[string]struct{ steps, want string }{
		"group":         {"  - {name: x, use: run-job, job: other, group: site}\n", "group is not allowed on run-job steps"},
		"max_parallel":  {"  - {name: x, use: run-job, job: other, max_parallel: 2}\n", "max_parallel is not allowed on run-job steps"},
		"no job":        {"  - {name: x, use: run-job}\n", `missing required field "job"`},
		"placeholder":   {"  - {name: x, use: run-job, job: \"{env}\"}\n", "must be written out"},
		"retry":         {"  - {name: x, use: run-job, job: other, retry: {attempts: 2}}\n", "retry is not allowed on run-job"},
		"long timeout":  {"  - {name: x, use: run-job, job: other, timeout: 13h}\n", "more than 12h"},
		"service":       {"  - {name: x, use: run-job, job: other, inputs: {a: \"{service}\"}}\n", "can use only {env}, {label}, {account} and {input"},
		"when service":  {"  - {name: x, use: run-job, job: other, when: '{service} == \"a\"'}\n", "its when can use only"},
		"versions":      {"  - {name: x, use: run-job, job: other, versions: latest}\n", "is not valid: write same"},
		"allow_failure": {"  - {name: x, use: run-job, job: other, allow_failure: true}\n", "allow_failure is not allowed on run-job steps"},
		"foreign":       {"  - {name: x, use: verify, group: site, url: \"https://e.org\", job: other}\n", "job is only allowed on run-job"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, problems := ParseJob("jobs/release.yaml", []byte(jobYAML(siteGroup, c.steps)))
			expectProblem(t, problems, c.want)
		})
	}
}

func TestRunJobScopeServiceNeedIsRefused(t *testing.T) {
	steps := "  - {name: build, use: verify, group: site, url: \"https://e.org\"}\n  - {name: x, use: run-job, job: other, needs: [{step: build, scope: service}]}\n"
	job, problems := ParseJob("jobs/release.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, genericInventory(t, apiService, siteService)), "cannot be used with a run-job step")
}

func TestRunJobIsRefusedAfterTheRunAndInStepsFiles(t *testing.T) {
	for _, block := range []string{"on_failure", "on_success", "always"} {
		steps := "  - {name: build, use: verify, group: site, url: \"https://e.org\"}\n" + block + ":\n  steps:\n    - {name: x, use: run-job, job: other}\n"
		_, problems := ParseJob("jobs/release.yaml", []byte(jobYAML(siteGroup, steps)))
		expectProblem(t, problems, "run-job, which "+block+".steps does not allow")
	}
	_, problems := ParseSteps("steps/shared.yaml", []byte("apiVersion: yumdrake/v1\nkind: Steps\nsteps:\n  - {name: x, use: run-job, job: other}\n"))
	expectProblem(t, problems, "run-job cannot be used in a steps file")
}

func runJobJob(id string, steps ...Step) Job {
	job := Job{File: id + ".yaml", ID: id, Labels: []string{"dev"}, Groups: []Group{{ID: "web", Services: []string{"site"}}}}
	job.Steps = append([]Step{{Name: "deploy", Use: "ecs-deploy", Group: "web"}}, steps...)
	return job
}

func runStep(name, child string) Step {
	return Step{Name: name, Use: "run-job", Job: child, Versions: "same", Needs: []Need{{Step: "deploy", Scope: "step"}}}
}

func TestCheckRunJobsCyclesAndDepth(t *testing.T) {
	a := runJobJob("a", runStep("go-b", "b"))
	b := runJobJob("b", runStep("go-c", "c"))
	c := runJobJob("c", runStep("go-a", "a"))
	jobs := map[string]Job{"a": a, "b": b, "c": c}
	for id, job := range jobs {
		problems := CheckRunJobs(job, jobs)
		expectProblem(t, problems, "leads back to this job")
		if !strings.Contains(problemsText(problems), id+" ->") {
			t.Errorf("job %s: the cycle path should start at the job: %s", id, problemsText(problems))
		}
	}
	self := runJobJob("s", runStep("go-s", "s"))
	expectProblem(t, CheckRunJobs(self, map[string]Job{"s": self}), "a job cannot start itself")

	// A cycle that appears when one job is changed in a later sync: c did not
	// start a before, and a, b are fine with the old c.
	oldC := runJobJob("c")
	if problems := CheckRunJobs(a, map[string]Job{"a": a, "b": b, "c": oldC}); len(problems) > 0 {
		t.Errorf("no cycle yet: %v", problems)
	}

	d4 := runJobJob("d4")
	d3 := runJobJob("d3", runStep("go", "d4"))
	d2 := runJobJob("d2", runStep("go", "d3"))
	d1 := runJobJob("d1", runStep("go", "d2"))
	d0 := runJobJob("d0", runStep("go", "d1"))
	chain := map[string]Job{"d0": d0, "d1": d1, "d2": d2, "d3": d3, "d4": d4}
	if problems := CheckRunJobs(d1, chain); len(problems) > 0 {
		t.Errorf("three levels are allowed: %v", problems)
	}
	expectProblem(t, CheckRunJobs(d0, chain), "4 levels deep, at most 3")
}

func TestCheckRunJobsMissingChildVersionsAndInputs(t *testing.T) {
	child := runJobJob("child")
	child.Steps = []Step{{Name: "deploy", Use: "ecs-deploy", Group: "web"}}
	child.Inputs = []Input{{Name: "clear_cdn", Type: InputBoolean}, {Name: "region", Type: InputText, Required: true}}
	parent := runJobJob("parent", Step{Name: "go", Use: "run-job", Job: "child", Versions: "same", Inputs: map[string]string{"clear_cdn": "maybe", "region": "{input.r}", "extra": "x"}})
	parent.Inputs = []Input{{Name: "r", Type: InputText}}
	problems := CheckRunJobs(parent, map[string]Job{"parent": parent, "child": child})
	expectProblem(t, problems, `input "extra"`)
	expectProblem(t, problems, "clear_cdn")

	missing := runJobJob("parent2", runStep("go", "nowhere"))
	expectProblem(t, CheckRunJobs(missing, map[string]Job{"parent2": missing}), `"nowhere", which is not a job of this repository`)

	noNamesake := runJobJob("parent3", runStep("go", "child"))
	noNamesake.Groups = []Group{{ID: "other", Services: []string{"site"}}}
	expectProblem(t, CheckRunJobs(noNamesake, map[string]Job{"parent3": noNamesake, "child": child}), `has no group with that id`)

	mapped := runJobJob("parent4", Step{Name: "go", Use: "run-job", Job: "child", GroupVersions: map[string]string{"web": "{input.v}", "ghost": "1"}})
	problems = CheckRunJobs(mapped, map[string]Job{"parent4": mapped, "child": child})
	expectProblem(t, problems, `names group "ghost"`)

	left := runJobJob("parent5", Step{Name: "go", Use: "run-job", Job: "child"})
	expectProblem(t, CheckRunJobs(left, map[string]Job{"parent5": left, "child": child}), "needs a version: write versions: same or map it")
}

// A step that a run-job step needs cannot be allowed to fail: the child would
// start after it failed.
func TestAllowFailureIsRefusedOnWhatARunJobStepNeeds(t *testing.T) {
	steps := "  - {name: check, use: verify, group: site, url: \"https://e.org\", allow_failure: true}\n  - {name: x, use: run-job, job: other, needs: [check]}\n"
	job, problems := ParseJob("jobs/release.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	got := allowNeedsProblems(job)
	if len(got) != 1 || !strings.Contains(got[0].Message, `step "x" needs it and changes what runs`) {
		t.Errorf("problems = %v", got)
	}
}

func TestCheckRunJobsRefusesTheSameJobStartedTwiceWithoutAnOrder(t *testing.T) {
	child := runJobJob("child")
	parent := runJobJob("p", runStep("one", "child"), runStep("two", "child"))
	jobs := map[string]Job{"p": parent, "child": child}
	expectProblem(t, CheckRunJobs(parent, jobs), `steps "one" and "two" both start job "child" and neither needs the other`)

	parent.Steps[2].Needs = append(parent.Steps[2].Needs, Need{Step: "one", Scope: "step"})
	if problems := CheckRunJobs(parent, map[string]Job{"p": parent, "child": child}); len(problems) > 0 {
		t.Errorf("ordered: %v", problems)
	}
}

func TestCheckRunJobsRefusesAGroupServiceBothListWithoutAnOrder(t *testing.T) {
	child := runJobJob("child")
	parent := runJobJob("p")
	parent.Steps = append(parent.Steps, Step{Name: "go", Use: "run-job", Job: "child", Versions: "same"})
	problems := CheckRunJobs(parent, map[string]Job{"p": parent, "child": child})
	expectProblem(t, problems, `steps "deploy" and "go" both change service "site" and neither needs the other`)
	for _, problem := range problems {
		if !problem.OtherJob {
			t.Errorf("a problem that depends on another job says so: %+v", problem)
		}
	}
}

func TestStepsOrderedFollowsNeedsInEitherDirection(t *testing.T) {
	job := Job{Steps: []Step{
		{Name: "a", Use: "ecs-deploy", Group: "g"},
		{Name: "b", Use: "ecs-deploy", Group: "g", Needs: []Need{{Step: "a", Scope: "step"}}},
		{Name: "c", Use: "ecs-deploy", Group: "g", Needs: []Need{{Step: "b", Scope: "step"}}},
		{Name: "d", Use: "ecs-deploy", Group: "g"},
	}}
	if !job.StepsOrdered("a", "c") || !job.StepsOrdered("c", "a") {
		t.Error("c needs a through b: ordered either way")
	}
	if job.StepsOrdered("a", "d") {
		t.Error("d needs nothing and nothing needs it")
	}
}

func TestOnFailureRestoreIsRefusedInAJobWithRunJobSteps(t *testing.T) {
	job := runJobJob("p", runStep("go", "child"))
	job.OnFailure = &OnFailure{Restore: true}
	got := ValidateJob(job, Inventory{})
	expectProblem(t, got, "on_failure.restore cannot be used in a job with run-job steps")
}

func TestTheReservedRunTextIsRefusedInEveryKindOfFile(t *testing.T) {
	jobText, err := os.ReadFile("testdata/valid/jobs/deploy-backend.yaml")
	if err != nil {
		t.Fatal(err)
	}
	marked := strings.Replace(string(jobText), `title: "Backend and microservices"`, `title: "x `+ReservedRunToken+`"`, 1)
	_, problems := ParseJob("job.yaml", []byte(marked))
	expectProblem(t, problems, "is reserved")

	serviceText, err := os.ReadFile("testdata/valid/services/orders.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, problems = ParseService("orders.yaml", []byte(serviceText)[:len(serviceText)])
	if len(problems) > 0 {
		t.Fatalf("the plain service is fine: %v", problems)
	}
	_, problems = ParseService("orders.yaml", append([]byte(serviceText), []byte("\n# "+ReservedRunToken+"\n")...))
	if len(problems) > 0 {
		t.Errorf("a comment is not a value: %v", problems)
	}
	withValue := strings.Replace(string(serviceText), "name:", "name: "+ReservedRunToken+"-", 1)
	if withValue != string(serviceText) {
		_, problems = ParseService("orders.yaml", []byte(withValue))
		expectProblem(t, problems, "is reserved")
	}
	_, problems = ParseSteps("steps.yaml", []byte("apiVersion: yumdrake/v1\nkind: Steps\nsteps:\n  - name: x\n    use: slack-message\n    channel: \"#a\"\n    text: \""+ReservedRunToken+"\"\n"))
	expectProblem(t, problems, "is reserved")
}

func TestOnlyAProblemThatAnotherJobDecidesIsMarkedSoSyncReadsItAgain(t *testing.T) {
	child := runJobJob("child")
	twice := runJobJob("p", runStep("one", "child"), runStep("two", "child"))
	for _, problem := range CheckRunJobs(twice, map[string]Job{"p": twice, "child": child}) {
		if strings.Contains(problem.Message, "start job") && problem.OtherJob {
			t.Errorf("a problem of the job's own file is not marked: %+v", problem)
		}
	}
}

// The outputs of a run-job step are one value per run: a step of any group that
// needs it may read them, and one that does not need it may not.
func TestRunJobOutputsAreReadByAStepOfAnyGroupThatNeedsIt(t *testing.T) {
	const start = "  - {name: start, use: run-job, job: deploy-frontends, versions: same}\n"
	tell := func(needs string) string {
		return `  - {name: tell, use: slack-message, group: site, channel: "#deploys", text: "run {steps.start.run} {steps.start.result}"` + needs + "}\n"
	}
	inv := genericInventory(t, apiService, siteService)
	validate := func(steps string) []Problem {
		job, problems := ParseJob("jobs/release.yaml", []byte(jobYAML(siteGroup, steps)))
		if len(problems) > 0 {
			t.Fatalf("parse: %v", problems)
		}
		return ValidateJob(job, inv)
	}
	if problems := validate(start + tell(", needs: [start]")); len(problems) > 0 {
		t.Errorf("a reader that needs the run-job step: %v", problems)
	}
	mid := `  - {name: mid, use: verify, group: site, url: "https://example.org", needs: [start]}` + "\n"
	if problems := validate(start + mid + tell(", needs: [mid]")); len(problems) > 0 {
		t.Errorf("a reader that needs it through another step: %v", problems)
	}
	expectProblem(t, validate(start+tell("")), `step "tell" uses {steps.start.run}, but does not need step "start"`)
	expectProblem(t, validate(start+strings.Replace(tell(", needs: [start]"), "{steps.start.result}", "{steps.start.other}", 1)), `step "start" (run-job) has no output "other"; it has: run, result`)
}
