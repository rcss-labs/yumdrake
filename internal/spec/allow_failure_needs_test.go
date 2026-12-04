package spec

import (
	"fmt"
	"testing"
)

func allowNeedsProblems(job Job) Problems {
	var problems Problems
	validateAllowFailureNeeds(job, func(line int, format string, args ...any) {
		problems = append(problems, Problem{Line: line, Message: fmt.Sprintf(format, args...)})
	})
	return problems
}

func TestAllowFailureIsRefusedOnAStepADeployNeeds(t *testing.T) {
	const want = `allow_failure is not allowed on step "migrate": step "deploy" needs it and changes what runs, so it must not run after a failure`
	for name, steps := range map[string][]Step{
		"directly": {
			{Name: "migrate", Use: "verify", Group: "a", AllowFailure: true},
			{Name: "deploy", Use: "ecs-deploy", Group: "a", Needs: []Need{{Step: "migrate", Scope: "service"}}},
		},
		"through a chain": {
			{Name: "migrate", Use: "verify", Group: "a", AllowFailure: true},
			{Name: "mid", Use: "verify", Group: "a", Needs: []Need{{Step: "migrate", Scope: "service"}}},
			{Name: "deploy", Use: "ecs-deploy", Group: "a", Needs: []Need{{Step: "mid", Scope: "service"}}},
		},
		"across groups and scopes": {
			{Name: "migrate", Use: "verify", Group: "a", AllowFailure: true},
			{Name: "mid", Use: "verify", Group: "b", Needs: []Need{{Step: "migrate", Scope: "step"}}},
			{Name: "deploy", Use: "s3-publish", Group: "c", Needs: []Need{{Step: "mid", Scope: "step"}}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			problems := allowNeedsProblems(Job{Steps: steps})
			if len(problems) != 1 || problems[0].Message != want {
				t.Fatalf("problems = %v, want %q", problems, want)
			}
		})
	}
}

func TestAllowFailureIsFineWhenNoDeployNeedsTheStep(t *testing.T) {
	job := Job{Steps: []Step{
		{Name: "warm", Use: "verify", Group: "a", AllowFailure: true},
		{Name: "tell", Use: "slack-message", Group: "a", Needs: []Need{{Step: "warm", Scope: "service"}}},
		{Name: "deploy", Use: "ecs-deploy", Group: "a"},
	}}
	if problems := allowNeedsProblems(job); len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
}

func TestAllowFailureNeededByADeployThroughAStepsFileIsRefused(t *testing.T) {
	file := includeStepsHeader + "steps:\n  - name: migrate\n    use: verify\n    group: backends\n    url: https://x.example.com\n    allow_failure: true\n  - name: ship\n    use: ecs-deploy\n    group: backends\n    needs: [migrate]\n"
	job, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n", map[string]string{"jobs/s.yaml": file})
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	got := allowNeedsProblems(job)
	if len(got) != 1 || got[0].Message != `allow_failure is not allowed on step "s-migrate": step "s-ship" needs it and changes what runs, so it must not run after a failure` {
		t.Fatalf("problems = %v", got)
	}
}

func TestAllowFailureIsRefusedWhenOnSuccessHoldsAStepThatChangesWhatRuns(t *testing.T) {
	ordinary := []Step{{Name: "migrate", Use: "verify", Group: "a", AllowFailure: true}, {Name: "build", Use: "verify", Group: "a"}}
	block := func(use string) *StepBlock {
		return &StepBlock{Steps: []Step{{Name: "switch", Use: use, Group: "a", OnSuccess: true}}}
	}
	const want = `allow_failure is not allowed on step "migrate": step "switch" of on_success.steps changes what runs, and it would run after a failure`
	got := allowNeedsProblems(Job{Steps: ordinary, OnSuccess: block("cf-origin")})
	if len(got) != 1 || got[0].Message != want {
		t.Fatalf("problems = %v, want %q", got, want)
	}
	if got := allowNeedsProblems(Job{Steps: ordinary, OnSuccess: block("slack-message")}); len(got) != 0 {
		t.Fatalf("slack-message in on_success: %v", got)
	}
	if got := allowNeedsProblems(Job{Steps: ordinary, Always: &StepBlock{Steps: []Step{{Name: "switch", Use: "cf-origin", Group: "a", Always: true}}}}); len(got) != 0 {
		t.Fatalf("cf-origin in always: %v", got)
	}
}
