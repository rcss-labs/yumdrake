package terraducktel

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
	"github.com/rcss-labs/yumdrake/internal/terraducktel/tdtfake"
)

func TestApplyHappyPathPlansAsksApprovesAndApplies(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.NextRun(tdtfake.Script{PlanPolls: 1, ApplyPolls: 1, Graph: graph(2, 1, 0),
		Steps: []tdt.RunStep{{Position: 1, Name: "OPA Policy Check", Status: "success"}, {Position: 2, Name: "Cost Estimation", Status: "success"}, {Position: 3, Name: "Initialize", Status: "success"}}})
	out := f.run()
	f.want(out, "succeeded")

	want := map[string]string{"run_id": "run-1", "workspace_id": wsID, "add": "2", "change": "1", "destroy": "0"}
	for k, v := range want {
		if out.Outputs[k] != v {
			t.Errorf("output %s = %q, want %q", k, out.Outputs[k], v)
		}
	}
	if !strings.HasSuffix(out.Outputs["run_url"], "/runs/run-1") {
		t.Errorf("run_url = %q", out.Outputs["run_url"])
	}
	res := resultOf(t, out)
	if res.ApprovedBy != "bob" || !res.NotUndone || res.Add != 2 || len(res.Changes) != 3 || len(res.Checks) != 2 {
		t.Errorf("result = %+v", res)
	}
	approves := f.calls("POST", "/approve")
	if len(approves) != 1 || !strings.Contains(approves[0].Body, "Approved in Yumdrake by bob for run #77") {
		t.Errorf("approve calls = %+v", approves)
	}
	if n, _, ended := f.approvals.counts(); n != 1 || ended != 1 {
		t.Errorf("opened %d, wait ended %d", n, ended)
	}
	req := f.approvals.opened[0]
	if len(req.From.Groups) != 1 || req.From.Groups[0] != "platform" || !strings.Contains(req.Summary, "OPA Policy Check: success") || !strings.Contains(req.Summary, "create aws_thing.t1") {
		t.Errorf("request = %+v", req)
	}
	if !strings.Contains(f.log(), "Plan: 2 to add, 1 to change, 0 to destroy") {
		t.Errorf("log lacks the summary:\n%s", f.log())
	}
	if keys := f.env.DoKeys(); len(keys) < 2 || keys[0] != fmt.Sprintf("create-run:%d", legID) {
		t.Errorf("Do keys = %v", keys)
	}
}

func TestApplyWithNoChangesSucceedsRejectsTheRunAndAsksNoOne(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.NextRun(tdtfake.Script{Graph: graph(0, 0, 0), Steps: []tdt.RunStep{planStep(0, 0, 0)}})
	out := f.run()
	f.want(out, "succeeded")
	if n, _, _ := f.approvals.counts(); n != 0 {
		t.Errorf("approval opened %d times", n)
	}
	if st := f.srv.Run("run-1").Status; st != tdt.StatusCancelled {
		t.Errorf("run status = %s", st)
	}
	rejects := f.calls("POST", "/reject")
	if len(rejects) != 1 || !strings.Contains(rejects[0].Body, "no changes") {
		t.Errorf("rejects = %+v", rejects)
	}
	if len(f.calls("POST", "/approve")) != 0 {
		t.Error("approved a run with no changes")
	}
}

func TestApplyThatDestroysIsRejectedUnlessAllowed(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.NextRun(tdtfake.Script{Graph: graph(0, 0, 1)})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "allow_destroy") {
		t.Errorf("short = %q", out.FailureShort)
	}
	rejects := f.calls("POST", "/reject")
	if len(rejects) != 1 || !strings.Contains(rejects[0].Body, "Yumdrake run #77: destroy not allowed") {
		t.Errorf("rejects = %+v", rejects)
	}
	if n, _, _ := f.approvals.counts(); n != 0 {
		t.Error("asked for approval of a forbidden destroy")
	}

	g := newFixture(t, true)
	g.plan.AllowDestroy = true
	g.approvals = decides(approval.Approved, "bob")
	g.srv.NextRun(tdtfake.Script{Graph: graph(0, 0, 1)})
	g.want(g.run(), "succeeded")
}

func TestApplyApprovedInTerraDuckTelIsRecordedWithdrawnAndCarriesOn(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = blocks()
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0), ApproveOutsideAfter: 2, OutsideReviewer: "carol", ApplyPolls: 1})
	out := f.run()
	f.want(out, "succeeded")
	res := resultOf(t, out)
	if res.ApprovedOutside != "carol" || res.ApprovedBy != "" || !res.NotUndone {
		t.Errorf("result = %+v", res)
	}
	if !strings.Contains(f.log(), "warn: Approved in TerraDuckTel by carol, not through Yumdrake; carrying on") {
		t.Errorf("log:\n%s", f.log())
	}
	if _, w, ended := f.approvals.counts(); w != 1 || ended != 1 {
		t.Errorf("withdrawn %d, wait goroutines ended %d (want 1, 1)", w, ended)
	}
	if len(f.calls("POST", "/approve")) != 0 {
		t.Error("approved again in TerraDuckTel")
	}
}

func TestApplyApprovedOutsideWithoutReviewerNamesSomeone(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = blocks()
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0), ApproveOutsideAfter: 1})
	out := f.run()
	f.want(out, "succeeded")
	if got := resultOf(t, out).ApprovedOutside; got != "someone in TerraDuckTel" {
		t.Errorf("approved_outside = %q", got)
	}
}

func TestApplyRejectedInYumdrakeRejectsTheRunAndFails(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Rejected, "dave")
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "dave") || f.srv.Run("run-1").Status != tdt.StatusCancelled {
		t.Errorf("short %q, run %s", out.FailureShort, f.srv.Run("run-1").Status)
	}
}

func TestApplyWhoseApprovalExpiresRejectsTheRunAndFails(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Expired, "")
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "expired") || f.srv.Run("run-1").Status != tdt.StatusCancelled {
		t.Errorf("short %q", out.FailureShort)
	}
}

func TestApplyNobodyApprovingWithinTheTimeoutFails(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = blocks()
	f.plan.ApprovalTimeout = time.Minute
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
	out := f.run()
	f.want(out, "failed")
	if _, w, _ := f.approvals.counts(); w != 1 {
		t.Errorf("withdrawn = %d", w)
	}
}

func TestCancelBeforeApplyWithdrawsAndStopsTheRun(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = blocks()
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
	f.clock.onSleep = func(n int) {
		if n == 4 {
			f.env.SetCancel(true)
		}
	}
	out := f.run()
	f.want(out, "cancelled")
	if st := f.srv.Run("run-1").Status; st != tdt.StatusCancelled {
		t.Errorf("run status = %s", st)
	}
	if _, w, ended := f.approvals.counts(); w != 1 || ended != 1 {
		t.Errorf("withdrawn %d ended %d", w, ended)
	}
}

func TestCancelDuringApplyingWaitsForTheApplyToFinish(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0), ApplyPolls: 3})
	f.env.AfterDo = func(e *runnertest.Env) {
		for _, k := range e.DoKeys() {
			if strings.HasPrefix(k, "approve:") {
				e.SetCancel(true)
			}
		}
	}
	out := f.run()
	f.want(out, "succeeded")
	if !strings.Contains(f.log(), "TerraDuckTel cannot cancel an apply; waiting for it to finish") {
		t.Errorf("log:\n%s", f.log())
	}
	if len(f.calls("POST", "/cancel")) != 0 {
		t.Error("asked TerraDuckTel to cancel an apply")
	}
}

func TestFailedPlanFailsTheLegWithTheErrorOutput(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.NextRun(tdtfake.Script{PlanEnd: tdt.StatusFailed, ErrorOutput: "Error: invalid provider"})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "invalid provider") || resultOf(t, out).NotUndone {
		t.Errorf("detail %q", out.FailureDetail)
	}
	if n, _, _ := f.approvals.counts(); n != 0 {
		t.Error("asked for approval of a failed plan")
	}
}

func TestFailedApplyCarriesTheCutErrorOutput(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0), ApplyEnd: tdt.StatusFailed, ErrorOutput: "Error: boom " + strings.Repeat("x", 5000)})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "boom") || len(out.FailureDetail) > 2100 {
		t.Errorf("detail length %d", len(out.FailureDetail))
	}
	if !resultOf(t, out).NotUndone {
		t.Error("a failed apply is still not undone by a restore")
	}
}

func TestApplyRefusesWhenTheWorkspaceHasAnActiveRun(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.AddRun(tdt.Run{ID: "run-ext", WorkspaceID: wsID, Status: tdt.StatusApplying})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "active") || len(f.calls("POST", "/runs")) != 0 {
		t.Errorf("short %q, creates %d", out.FailureShort, len(f.calls("POST", "/runs")))
	}
}

func TestResumeAfterRestartContinuesTheCheckpointedRun(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
	cl, _ := tdt.New(f.srv.URL, apiKey, nil)
	created, err := cl.CreateRun(f.ctx, wsID, tdt.RunRequest{Command: "apply"})
	if err != nil {
		t.Fatal(err)
	}
	cp, _ := json.Marshal(checkpoint{RunID: created.ID, Phase: phasePlan, PlanStarted: t0})
	f.env.Resumed = cp
	out := f.run()
	f.want(out, "succeeded")
	if n := len(f.calls("POST", "/runs")); n != 1 {
		t.Errorf("runs created = %d, want only the one made before the restart", n)
	}
}

func TestAnAmbiguousCreateEndsUnknownAndNeverCreatesAgain(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: "create-run", Key: fmt.Sprintf("create-run:%d", legID), State: "intended"}}
	out := f.run()
	f.want(out, "unknown")
	if len(f.calls("POST", "/runs")) != 0 {
		t.Error("created a second run")
	}
}

func TestARefusedCreateFailsWithoutLeakingTheKey(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.SetVisible("other")
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "nothing was started") && !strings.Contains(out.FailureShort, "could not check") {
		t.Errorf("short %q", out.FailureShort)
	}
}

func TestShutdownWhileWaitingForApprovalLeavesTheRequestOpen(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = blocks()
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	f.ctx = ctx
	f.clock.onSleep = func(n int) {
		if n == 4 {
			cancel()
		}
	}
	out := f.run()
	f.want(out, "unknown")
	if _, w, ended := f.approvals.counts(); w != 0 || ended != 1 {
		t.Errorf("withdrawn %d (want 0), wait ended %d (want 1)", w, ended)
	}
	if len(f.calls("POST", "/reject"))+len(f.calls("POST", "/cancel")) != 0 {
		t.Error("touched the TerraDuckTel run on shutdown")
	}
}

func TestSecretVariablesAreSentIsSecretAndNeverLogged(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.plan.Variables = map[string]string{"image_tag": "1.2.3"}
	f.plan.SecretVariables = []manifest.PlannedSecret{{Env: "db_password", Name: "payments-db", ARN: secretAR}}
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0), ErrorOutput: "x"})
	out := f.run()
	f.want(out, "succeeded")
	creates := f.calls("POST", "/runs")
	if len(creates) != 1 {
		t.Fatalf("creates = %d", len(creates))
	}
	var req tdt.RunRequest
	if err := json.Unmarshal([]byte(creates[0].Body), &req); err != nil {
		t.Fatal(err)
	}
	got := map[string]tdt.Variable{}
	for _, v := range req.Variables {
		got[v.Key] = v
	}
	if v := got["db_password"]; !v.IsSecret || v.Value != dbSecret {
		t.Errorf("db_password = %+v", v)
	}
	if v := got["image_tag"]; v.IsSecret || v.Value != "1.2.3" {
		t.Errorf("image_tag = %+v", v)
	}
	// scan (run by f.run) found neither the secret nor the key anywhere.
}

func TestAnUnreadableSecretFailsBeforeAnythingIsCreated(t *testing.T) {
	f := newFixture(t, true)
	f.plan.SecretVariables = []manifest.PlannedSecret{{Env: "db_password", Name: "payments-db", ARN: "arn:aws:secretsmanager:us-east-1:123456789012:secret:missing"}}
	out := f.run()
	f.want(out, "failed")
	if len(f.calls("POST", "/runs")) != 0 {
		t.Error("created a run without its secret")
	}
}

func TestTheKeyNeverAppearsInLogsOrTheResult(t *testing.T) {
	for _, name := range []string{"applied", "failed apply", "rejected"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, true)
			f.approvals = decides(approval.Approved, "bob")
			sc := tdtfake.Script{Graph: graph(1, 0, 0)}
			switch name {
			case "failed apply":
				sc.ApplyEnd, sc.ErrorOutput = tdt.StatusFailed, "Error: boom"
			case "rejected":
				f.approvals = decides(approval.Rejected, "dave")
			}
			f.srv.NextRun(sc)
			out := f.run() // run() scans every log line, the outcome, checkpoint and operations
			if out.State == "" {
				t.Fatal("no outcome")
			}
			if strings.Contains(f.log(), apiKey) {
				t.Error("key in log")
			}
		})
	}
}

func TestAFailedApplyThatEchoesASecretValueIsMasked(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.plan.SecretVariables = []manifest.PlannedSecret{{Env: "db_password", Name: "payments-db", ARN: secretAR}}
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0), ApplyEnd: tdt.StatusFailed, ErrorOutput: "Error: login failed for " + dbSecret})
	out := f.run() // run() fails the test when the value shows in a log line or the outcome
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "***") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
}

// Nothing outside the executor bounds a leg (the runner heartbeats its lease
// and the engine only times out run-job children), so the phases carry the
// timeouts: waiting for approval is bounded by ApprovalTimeout alone, however
// short PlanTimeout is.
func TestApplyWaitingForApprovalLongerThanThePlanTimeoutIsNotTimedOut(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = blocks()
	f.plan.PlanTimeout = time.Minute
	f.plan.ApprovalTimeout = time.Hour
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0), ApproveOutsideAfter: 200, OutsideReviewer: "carol", ApplyPolls: 1}) // about 33 minutes of 10s polls
	out := f.run()
	f.want(out, "succeeded")
	if waited := f.clock.t.Sub(t0); waited < 30*time.Minute {
		t.Fatalf("the leg waited only %s; the test no longer exercises a wait beyond the plan timeout", waited)
	}
}
