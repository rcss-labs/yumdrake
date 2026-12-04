package lambdainvoke

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
)

func TestACallReportsItsStatusAndTheAnswer(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":true,"orders":3}`))
	out := f.run()
	f.want(out, "succeeded")
	if len(out.Outputs) != 2 || out.Outputs["status"] != "200" || out.Outputs["result"] != `{"ok":true,"orders":3}` {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestAnEmptyAnswerIsAnEmptyResult(t *testing.T) {
	f := newFixture(t, answer(200, ""))
	f.plan.ExpectText = ""
	out := f.run()
	f.want(out, "succeeded")
	if out.Outputs["status"] != "200" || out.Outputs["result"] != "" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

// The answer is judged again after a restart from what was recorded, and its
// outputs are those of that record, with no second call.
func TestARecordedAnswerGivesTheSameOutputsAfterARestart(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":true}`))
	f.want(f.run(), "succeeded")
	again := &fixture{t: t, aws: f.aws, env: &runnertest.Env{Attempt: 2, PresetOps: f.env.OpsSnapshot()}, clock: f.clock, plan: f.plan}
	out := again.run()
	again.want(out, "succeeded")
	if len(f.aws.calls) != 1 {
		t.Fatalf("the function was called %d times", len(f.aws.calls))
	}
	if out.Outputs["status"] != "200" || out.Outputs["result"] != `{"ok":true}` {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestAnAnswerThatFailsTheLegGivesNoOutputs(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":false}`))
	f.plan.ExpectText = `"ok":true`
	out := f.run()
	f.want(out, "failed")
	if len(out.Outputs) != 0 {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

//nolint:gosec // a made-up value for the test
const answerWithSecret = `{"ok":true,"password":"hunter2-value"}`

func maskingSecret(context.Context, []byte) (func(string) string, error) {
	return func(text string) string { return strings.ReplaceAll(text, "hunter2-value", "***") }, nil
}

func TestTheAnswerInTheLogIsMaskedWhenTheRunHasSecrets(t *testing.T) {
	f := newFixture(t, answer(200, answerWithSecret))
	f.masker = maskingSecret
	f.want(f.run(), "succeeded")
	if strings.Contains(f.log(), "hunter2-value") || !strings.Contains(f.log(), `"password":"***"`) {
		t.Errorf("the log:\n%s", f.log())
	}
}

func TestAFailureDetailMasksTheAnswerToo(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":false,"password":"hunter2-value"}`))
	f.masker = maskingSecret
	out := f.run()
	f.want(out, "failed")
	if strings.Contains(out.FailureDetail+out.FailureShort+f.log(), "hunter2-value") {
		t.Errorf("detail %q\nlog:\n%s", out.FailureDetail, f.log())
	}
}

func TestWhenTheSecretsCannotBeReadTheAnswerIsNotShown(t *testing.T) {
	f := newFixture(t, answer(200, answerWithSecret))
	f.masker = func(context.Context, []byte) (func(string) string, error) {
		return nil, errors.New(`secret "db" could not be read (ThrottlingException)`)
	}
	out := f.run()
	f.want(out, "succeeded")
	if !strings.Contains(f.log(), "answer not shown: the run's secrets could not be read to mask it") {
		t.Errorf("the log:\n%s", f.log())
	}
	if strings.Contains(f.log(), "ok") && strings.Contains(f.log(), "password") {
		t.Errorf("the answer is in the log:\n%s", f.log())
	}
}

func TestARunWithoutSecretsLogsTheAnswerAsBefore(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":true}`))
	f.masker = func(context.Context, []byte) (func(string) string, error) { return nil, nil }
	f.want(f.run(), "succeeded")
	if !strings.Contains(f.log(), `Answer: {"ok":true}`) {
		t.Errorf("the log:\n%s", f.log())
	}
}
