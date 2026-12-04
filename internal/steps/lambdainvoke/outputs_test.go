package lambdainvoke

import (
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
