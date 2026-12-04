package resolve_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

func slackStep(text string) spec.Step {
	return spec.Step{Name: "tell", Use: "slack-message", Group: "site", Channel: "#support", Text: text}
}

func TestSlackMessagePlanShowsTheFilledInChannelAndText(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{slackStep("{service} {version} goes to {env} ({label}, run {run}), bucket {bucket}")})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	steps := serviceOf(t, m, "site").Steps
	if len(steps) != 1 || steps[0].Use != "slack-message" || steps[0].Channel != "#support" {
		t.Fatalf("resolved steps = %+v", steps)
	}
	want := "site 1.2.3 goes to prod-1 (prod, run 42), bucket site-bucket"
	if steps[0].Text != want {
		t.Errorf("text = %q, want %q", steps[0].Text, want)
	}
}

// Review focus 4: a var cannot inject a mention or a link; the text the author wrote is left as written.
func TestSlackMessagePlanEscapesFilledInValuesOnly(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{slackStep("*{bucket}* <!here> & more")})
	inv := inventory()
	inv.Services["site"] = spec.Service{Name: "site", Environments: map[string]spec.ServiceEnv{"prod-1": {
		Vars: map[string]string{"bucket": "<!channel> <@U123> <https://evil.example|click> &"},
	}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	got := serviceOf(t, m, "site").Steps[0].Text
	want := "*&lt;!channel&gt; &lt;@U123&gt; &lt;https://evil.example|click&gt; &amp;* <!here> & more"
	if got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	// An approver reads the values as they are, not as Slack will have them escaped.
	shown := serviceOf(t, m, "site").Steps[0].TextShown
	wantShown := "*<!channel> <@U123> <https://evil.example|click> &* <!here> & more"
	if shown != wantShown {
		t.Errorf("text shown = %q, want %q", shown, wantShown)
	}
}

func TestSlackMessagePlanFailsWhenTheTextFillsInEmpty(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{slackStep("{nothing}")})
	inv := inventory()
	inv.Services["site"] = spec.Service{Name: "site", Environments: map[string]spec.ServiceEnv{"prod-1": {
		Vars: map[string]string{"nothing": ""},
	}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	out, _ := h.run(t, task)
	if out.State != "failed" {
		t.Fatalf("State = %q, want failed for a message that is empty once filled in", out.State)
	}
}

// An output is not known when the run is planned: the plan keeps the placeholder
// as written, doubles every literal brace so what is filled in later reads back
// exactly the outputs, and marks the field.
func TestThePlanKeepsAnOutputPlaceholderAndMarksTheField(t *testing.T) {
	producer := runCodeStep()
	producer.Outputs = []string{"bundle"}
	reader := slackStep("{service} built {steps.build.bundle} {{not a placeholder}}")
	reader.Needs = []spec.Need{{Step: "build", Scope: "step"}}
	h, task := newFrontendHarness(t, []spec.Step{producer, reader})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	var tell manifest.StepPlan
	for _, step := range serviceOf(t, m, "site").Steps {
		if step.Name == "tell" {
			tell = step
		}
	}
	if want := "site built {steps.build.bundle} {{not a placeholder}}"; tell.Text != want {
		t.Errorf("text = %q, want %q", tell.Text, want)
	}
	if len(tell.FillIn) != 1 || tell.FillIn[0] != "text" {
		t.Errorf("fill in = %v, want [text]", tell.FillIn)
	}
	for _, step := range serviceOf(t, m, "site").Steps {
		if step.Name == "build" && len(step.FillIn) != 0 {
			t.Errorf("a step that reads nothing is marked: %v", step.FillIn)
		}
	}
}

func TestAValueTheVarsMakeLookLikeAnOutputIsNotFilledInLater(t *testing.T) {
	reader := slackStep("{bucket} and {steps.build.bundle}")
	producer := runCodeStep()
	producer.Outputs = []string{"bundle"}
	reader.Needs = []spec.Need{{Step: "build", Scope: "step"}}
	h, task := newFrontendHarness(t, []spec.Step{producer, reader})
	inv := inventory()
	inv.Services["site"] = spec.Service{Name: "site", Environments: map[string]spec.ServiceEnv{"prod-1": {
		Vars: map[string]string{"bucket": "{steps.build.bundle}"},
	}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	for _, step := range serviceOf(t, m, "site").Steps {
		if step.Name == "tell" && step.Text != "{{steps.build.bundle}} and {steps.build.bundle}" {
			t.Errorf("text = %q: a var's text must stay data", step.Text)
		}
	}
}

// A message of the job's on_failure block is planned with the run, like any
// step, and marked as held back so an approver sees what runs only on failure.
func TestFailureStepIsPlannedAndMarkedOnFailure(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", URL: "https://x.example.com"}})
	var job spec.Job
	if err := json.Unmarshal(task.Run.JobSnapshot, &job); err != nil {
		t.Fatal(err)
	}
	failureMessage := slackStep("{service} failed in {env}")
	failureMessage.Name, failureMessage.OnFailure = "tell-oncall", true
	job.OnFailure = &spec.OnFailure{Steps: []spec.Step{failureMessage}}
	task.Run.JobSnapshot = mustJSON(t, job)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	steps := serviceOf(t, m, "site").Steps
	var tell *manifest.StepPlan
	for i := range steps {
		if steps[i].Name == "tell-oncall" {
			tell = &steps[i]
		}
	}
	if tell == nil {
		t.Fatalf("the plan has no entry for the failure step: %+v", steps)
	}
	if !tell.OnFailure || tell.Text != "site failed in prod-1" {
		t.Errorf("failure step plan = %+v", *tell)
	}
	for _, step := range steps {
		if step.Name != "tell-oncall" && step.OnFailure {
			t.Errorf("ordinary step %s is marked as a failure step", step.Name)
		}
	}
}

// A message of the on_success or always block is planned with the run and marked
// with its phase, so an approver sees what runs after the run and when.
func TestOnSuccessAndAlwaysStepsArePlannedAndMarkedWithTheirPhase(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", URL: "https://x.example.com"}})
	var job spec.Job
	if err := json.Unmarshal(task.Run.JobSnapshot, &job); err != nil {
		t.Fatal(err)
	}
	success := slackStep("{service} is live in {env}")
	success.Name, success.OnSuccess = "tell-team", true
	always := slackStep("{service} done")
	always.Name, always.Always = "tell-always", true
	job.OnSuccess = &spec.StepBlock{Steps: []spec.Step{success}}
	job.Always = &spec.StepBlock{Steps: []spec.Step{always}}
	task.Run.JobSnapshot = mustJSON(t, job)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	phases := map[string]string{}
	texts := map[string]string{}
	for _, step := range serviceOf(t, m, "site").Steps {
		phases[step.Name], texts[step.Name] = step.Phase, step.Text
	}
	if phases["check"] != "" || phases["tell-team"] != spec.PhaseOnSuccess || phases["tell-always"] != spec.PhaseAlways {
		t.Errorf("phases = %v", phases)
	}
	if texts["tell-team"] != "site is live in prod-1" || texts["tell-always"] != "site done" {
		t.Errorf("texts = %v", texts)
	}
}
