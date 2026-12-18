package terraducktel

import (
	"strings"
	"testing"
	"time"

	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
	"github.com/rcss-labs/yumdrake/internal/terraducktel/tdtfake"
)

func TestPlanStepSucceedsAtPlannedAndNeverApproves(t *testing.T) {
	f := newFixture(t, false)
	f.srv.NextRun(tdtfake.Script{PlanPolls: 1, Graph: graph(1, 2, 0)})
	out := f.run()
	f.want(out, "succeeded")
	if out.Outputs["add"] != "1" || out.Outputs["change"] != "2" || out.Outputs["destroy"] != "0" || out.Outputs["run_id"] != "run-1" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if !strings.Contains(f.calls("POST", "/runs")[0].Body, `"command":"plan"`) {
		t.Errorf("body = %s", f.calls("POST", "/runs")[0].Body)
	}
	if len(f.calls("POST", "/approve"))+len(f.calls("POST", "/cancel"))+len(f.calls("POST", "/reject")) != 0 {
		t.Error("a plan step changed the run")
	}
	if resultOf(t, out).NotUndone {
		t.Error("a plan is not an apply")
	}
}

func TestPlanStepExpectNoChangesFailsOnAnyChange(t *testing.T) {
	f := newFixture(t, false)
	f.plan.Expect = "no-changes"
	f.srv.NextRun(tdtfake.Script{Graph: graph(0, 1, 0)})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "expected no changes") {
		t.Errorf("short = %q", out.FailureShort)
	}

	g := newFixture(t, false)
	g.plan.Expect = "no-changes"
	g.srv.NextRun(tdtfake.Script{Graph: graph(0, 0, 0), Steps: []tdt.RunStep{planStep(0, 0, 0)}})
	g.want(g.run(), "succeeded")
}

func TestPlanStepFailedPlanFailsWithTheErrorOutput(t *testing.T) {
	f := newFixture(t, false)
	f.srv.NextRun(tdtfake.Script{PlanEnd: tdt.StatusFailed, ErrorOutput: "Error: no credentials"})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "no credentials") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
}

func TestPlanTakingTooLongCancelsTheRunAndFails(t *testing.T) {
	f := newFixture(t, false)
	f.plan.PlanTimeout = time.Minute
	f.srv.NextRun(tdtfake.Script{PlanPolls: 1000, Graph: graph(1, 0, 0)})
	out := f.run()
	f.want(out, "failed")
	if f.srv.Run("run-1").Status != tdt.StatusCancelled || !strings.Contains(out.FailureShort, "did not finish") {
		t.Errorf("status %s, short %q", f.srv.Run("run-1").Status, out.FailureShort)
	}
}

func TestCancelWhilePlanningCancelsTheTerraDuckTelRun(t *testing.T) {
	f := newFixture(t, false)
	f.srv.NextRun(tdtfake.Script{PlanPolls: 1000, Graph: graph(1, 0, 0)})
	f.clock.onSleep = func(n int) {
		if n == 2 {
			f.env.SetCancel(true)
		}
	}
	out := f.run()
	f.want(out, "cancelled")
	if f.srv.Run("run-1").Status != tdt.StatusCancelled {
		t.Errorf("status = %s", f.srv.Run("run-1").Status)
	}
}
