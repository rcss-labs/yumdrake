package terraducktel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
	"github.com/rcss-labs/yumdrake/internal/terraducktel/tdtfake"
)

// failing wraps the client so single calls can be made to fail.
type failing struct {
	tdt.API
	createErr, approveErr, rejectErr, cancelErr, graphErr error
	// runErr, when set, is asked before each read of the run.
	runErr func() error
}

func (c failing) CreateRun(ctx context.Context, ws string, req tdt.RunRequest) (tdt.Run, error) {
	if c.createErr != nil {
		return tdt.Run{}, c.createErr
	}
	return c.API.CreateRun(ctx, ws, req)
}

func (c failing) Approve(ctx context.Context, id, comment string) error {
	if c.approveErr != nil {
		return c.approveErr
	}
	return c.API.Approve(ctx, id, comment)
}

func (c failing) Reject(ctx context.Context, id, comment string) error {
	if c.rejectErr != nil {
		return c.rejectErr
	}
	return c.API.Reject(ctx, id, comment)
}

func (c failing) Cancel(ctx context.Context, id string) error {
	if c.cancelErr != nil {
		return c.cancelErr
	}
	return c.API.Cancel(ctx, id)
}

func (c failing) Graph(ctx context.Context, id string) (tdt.Graph, error) {
	if c.graphErr != nil {
		return tdt.Graph{}, c.graphErr
	}
	return c.API.Graph(ctx, id)
}

func (c failing) Run(ctx context.Context, id string) (tdt.Run, error) {
	if c.runErr != nil {
		if err := c.runErr(); err != nil {
			return tdt.Run{}, err
		}
	}
	return c.API.Run(ctx, id)
}

func apiErr(status int, detail string) error {
	return &tdt.APIError{Method: "POST", Path: "/x", Status: status, Detail: detail}
}

// planStep is the "Terraform Plan" step of the run's timeline with its counts.
func planStep(add, change, destroy int) tdt.RunStep {
	return tdt.RunStep{Position: 5, Name: "Terraform Plan", Status: "success",
		SummaryJSON: fmt.Sprintf(`{"add":%d,"change":%d,"destroy":%d}`, add, change, destroy)}
}

// existingRun creates a run in the fake before the leg starts, as an earlier
// attempt would have.
func (f *fixture) existingRun(sc tdtfake.Script) string {
	f.t.Helper()
	f.srv.NextRun(sc)
	cl, _ := tdt.New(f.srv.URL, apiKey, nil)
	created, err := cl.CreateRun(f.ctx, wsID, tdt.RunRequest{Command: "apply"})
	if err != nil {
		f.t.Fatal(err)
	}
	return created.ID
}

func (f *fixture) presetDone(name, key string, result string) {
	f.env.PresetOps = append(f.env.PresetOps, store.Op{ID: int64(len(f.env.PresetOps) + 1), Seq: len(f.env.PresetOps) + 1, Name: name, Key: key, State: "done", Result: json.RawMessage(result)})
}

func (f *fixture) withSecret() {
	f.plan.SecretVariables = []manifest.PlannedSecret{{Env: "db_password", Name: "payments-db", ARN: secretAR}}
}

func (f *fixture) checkpointAt(runID, phase string) {
	cp, _ := json.Marshal(checkpoint{RunID: runID, Phase: phase, PlanStarted: t0, ApprovalStarted: t0})
	f.env.Resumed = cp
}

// M1: a create that is recorded but has no checkpoint must still mask.
func TestACreateWithoutACheckpointStillMasksTheSecret(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.withSecret()
	id := f.existingRun(tdtfake.Script{Graph: graph(1, 0, 0), ApplyEnd: tdt.StatusFailed, ErrorOutput: "Error: login failed for " + dbSecret})
	f.presetDone("create-run", fmt.Sprintf("create-run:%d", legID), `{"run_id":"`+id+`"}`)
	out := f.run() // run() fails the test when the value shows anywhere
	f.want(out, "failed")
	if !strings.Contains(out.FailureDetail, "***") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
}

func TestAnExistingRunWhoseSecretCannotBeReadEndsUnknownWithoutFollowing(t *testing.T) {
	for _, name := range []string{"create without checkpoint", "checkpoint"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, true)
			f.approvals = decides(approval.Approved, "bob")
			f.withSecret()
			f.secrets = fakeSecrets{values: map[string]string{}}
			id := f.existingRun(tdtfake.Script{Graph: graph(1, 0, 0), ApplyEnd: tdt.StatusFailed, ErrorOutput: "Error: " + dbSecret})
			if name == "checkpoint" {
				f.checkpointAt(id, phasePlan)
			} else {
				f.presetDone("create-run", fmt.Sprintf("create-run:%d", legID), `{"run_id":"`+id+`"}`)
			}
			out := f.run()
			f.want(out, "unknown")
			if n := len(f.calls("GET", "/runs/"+id)); n != 0 {
				t.Errorf("followed the run unmasked (%d reads)", n)
			}
			if strings.Contains(f.log(), "nothing was started") {
				t.Errorf("the log says nothing was started, but the run exists:\n%s", f.log())
			}
		})
	}
}

// M2: a graph with no nodes is not proof of "no changes".
func TestAnEmptyGraphIsNotTakenAsNoChanges(t *testing.T) {
	t.Run("apply", func(t *testing.T) {
		f := newFixture(t, true)
		f.approvals = decides(approval.Approved, "bob")
		f.srv.NextRun(tdtfake.Script{Graph: tdt.Graph{}})
		out := f.run()
		f.want(out, "failed")
		if n, _, _ := f.approvals.counts(); n != 0 {
			t.Error("asked for approval of a plan nobody could read")
		}
		if len(f.calls("POST", "/reject"))+len(f.calls("POST", "/cancel")) != 1 {
			t.Errorf("the run was not stopped: %v", f.srv.Calls())
		}
	})
	t.Run("plan", func(t *testing.T) {
		f := newFixture(t, false)
		f.srv.NextRun(tdtfake.Script{Graph: tdt.Graph{}})
		f.want(f.run(), "failed")
	})
}

func TestAnEmptyGraphConfirmedByThePlanStepIsNoChanges(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.NextRun(tdtfake.Script{Graph: tdt.Graph{}, Steps: []tdt.RunStep{planStep(0, 0, 0)}})
	f.want(f.run(), "succeeded")
	if n, _, _ := f.approvals.counts(); n != 0 {
		t.Error("asked for approval of a plan with no changes")
	}
}

func TestAnEmptyGraphWithChangesInThePlanStepTakesTheCountsFromTheStep(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.srv.NextRun(tdtfake.Script{Graph: tdt.Graph{}, Steps: []tdt.RunStep{planStep(2, 0, 0)}})
	out := f.run()
	f.want(out, "succeeded")
	if res := resultOf(t, out); res.Add != 2 {
		t.Errorf("add = %d, want 2", res.Add)
	}
	if n, _, _ := f.approvals.counts(); n != 1 {
		t.Errorf("approvals opened = %d, want 1", n)
	}
}

// M4: a restart in the approval phase while TerraDuckTel is already applying.
func TestRestartInTheApprovalPhaseAfterYumdrakeApprovedKeepsTheApprover(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = blocks()
	id := f.existingRun(tdtfake.Script{Graph: graph(1, 0, 0), PlanEnd: tdt.StatusApplying, ApplyPolls: 1})
	f.presetDone("approve", fmt.Sprintf("approve:%d", legID), `{"approved_by":"bob"}`)
	f.checkpointAt(id, phaseApproval)
	out := f.run()
	f.want(out, "succeeded")
	res := resultOf(t, out)
	if res.ApprovedBy != "bob" || res.ApprovedOutside != "" {
		t.Errorf("approved by %q, outside %q; want bob, none", res.ApprovedBy, res.ApprovedOutside)
	}
	if strings.Contains(f.log(), "Approved in TerraDuckTel") {
		t.Errorf("a Yumdrake approval was reported as outside:\n%s", f.log())
	}
}

func TestRestartInTheApprovalPhaseWhenApprovedInTerraDuckTelWithdrawsTheRequest(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = blocks()
	id := f.existingRun(tdtfake.Script{Graph: graph(1, 0, 0), PlanEnd: tdt.StatusApplying, ApplyPolls: 1})
	f.checkpointAt(id, phaseApproval)
	out := f.run()
	f.want(out, "succeeded")
	if res := resultOf(t, out); res.ApprovedOutside == "" || res.ApprovedBy != "" {
		t.Errorf("approved by %q, outside %q; want outside only", res.ApprovedBy, res.ApprovedOutside)
	}
	if opened, withdrawn, _ := f.approvals.counts(); opened != 1 || withdrawn != 1 {
		t.Errorf("opened %d, withdrawn %d; want 1, 1", opened, withdrawn)
	}
}

// m4: a leg must not end failed when the TerraDuckTel run could not be stopped.
func TestAnUnstoppableRunEndsUnknownWhateverTheReason(t *testing.T) {
	stuck := func(c tdt.API) tdt.API {
		return failing{API: c, rejectErr: apiErr(500, "boom"), cancelErr: apiErr(500, "boom")}
	}
	cases := []struct {
		name  string
		setup func(f *fixture)
	}{
		{"rejected", func(f *fixture) { f.approvals = decides(approval.Rejected, "dave") }},
		{"expired", func(f *fixture) { f.approvals = decides(approval.Expired, "") }},
		{"cancelled approval", func(f *fixture) { f.approvals = decides(approval.Cancelled, "") }},
		{"timeout", func(f *fixture) { f.approvals = blocks(); f.plan.ApprovalTimeout = time.Minute }},
		{"open failure", func(f *fixture) { f.approvals = blocks(); f.approvals.openErr = errors.New("db down") }},
		{"no approval engine", func(f *fixture) {}},
		{"unreadable plan", func(f *fixture) {
			f.approvals = decides(approval.Approved, "bob")
			f.wrap = func(c tdt.API) tdt.API {
				return failing{API: c, rejectErr: apiErr(500, "boom"), cancelErr: apiErr(500, "boom"), graphErr: apiErr(500, "no graph")}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, true)
			f.wrap = stuck
			tc.setup(f)
			f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
			out := f.run()
			f.want(out, "unknown")
			if !strings.Contains(out.FailureShort, "may still") {
				t.Errorf("short %q does not say the run may still wait", out.FailureShort)
			}
		})
	}
}

// m8 gaps.
func TestACancelledApprovalEndsCancelledAndStopsTheRun(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Cancelled, "")
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
	f.want(f.run(), "cancelled")
}

func TestTheApprovalNotPassedOnEndsFailedOnARefusalAndUnknownOtherwise(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		state string
	}{{"refused", apiErr(403, "no"), "failed"}, {"server error", apiErr(502, "bad gateway"), "unknown"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, true)
			f.approvals = decides(approval.Approved, "bob")
			f.wrap = func(c tdt.API) tdt.API { return failing{API: c, approveErr: tc.err} }
			f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
			f.want(f.run(), tc.state)
		})
	}
}

func TestOnlyARefusedCreateIsDefinite(t *testing.T) {
	for _, tc := range []struct {
		status int
		state  string
	}{{499, "failed"}, {500, "unknown"}} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			f := newFixture(t, true)
			f.wrap = func(c tdt.API) tdt.API { return failing{API: c, createErr: apiErr(tc.status, "x")} }
			f.want(f.run(), tc.state)
		})
	}
}

func TestTheApplyTimeoutIsNotTheApprovalTimeout(t *testing.T) {
	f := newFixture(t, true)
	f.approvals = decides(approval.Approved, "bob")
	f.plan.ApplyTimeout = time.Minute
	f.plan.ApprovalTimeout = 24 * time.Hour
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0), ApplyPolls: 100000})
	out := f.run()
	f.want(out, "unknown")
	if waited := f.clock.t.Sub(t0); waited > 10*time.Minute {
		t.Errorf("followed the apply for %s, past its one-minute timeout", waited)
	}
}

func TestASecretEchoedByAnErrorIsMaskedInTheLogAndTheOutcome(t *testing.T) {
	f := newFixture(t, true)
	f.withSecret()
	f.approvals = decides(approval.Approved, "bob")
	f.wrap = func(c tdt.API) tdt.API {
		return failing{API: c, graphErr: apiErr(500, "plan of "+dbSecret+" unreadable")}
	}
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
	out := f.run() // run() scans every log line and the outcome
	f.want(out, "failed")
	if !strings.Contains(f.log(), "***") || !strings.Contains(out.FailureDetail, "***") {
		t.Errorf("not masked: %q\n%s", out.FailureDetail, f.log())
	}
}

// Nits.
func TestARefusedCreateThatEchoesASecretIsMaskedInTheRecordedOperation(t *testing.T) {
	f := newFixture(t, true)
	f.withSecret()
	f.wrap = func(c tdt.API) tdt.API {
		return failing{API: c, createErr: apiErr(422, "invalid value "+dbSecret+" for db_password")}
	}
	out := f.run() // run() scans the recorded operations too
	f.want(out, "failed")
}

func TestTheApprovalSummaryIsMasked(t *testing.T) {
	f := newFixture(t, true)
	f.withSecret()
	f.approvals = decides(approval.Approved, "bob")
	g := graph(1, 0, 0)
	g.Nodes[0].Address = "aws_thing." + dbSecret
	f.srv.NextRun(tdtfake.Script{Graph: g})
	f.want(f.run(), "succeeded") // run() scans what the approvers are shown
}

// A decision that arrives right after a failed read has no run status to
// judge by; it must still reject, not cancel.
func TestARejectionAfterAFailedReadRejectsTheRun(t *testing.T) {
	f := newFixture(t, true)
	released := make(chan struct{})
	f.approvals = newApprovals(func() (approval.Decision, bool) {
		<-released
		return approval.Decision{Outcome: approval.Rejected, By: []approval.Person{{Name: "dave"}}}, true
	})
	failedReads := 0
	f.wrap = func(c tdt.API) tdt.API {
		return failing{API: c, runErr: func() error {
			f.approvals.mu.Lock()
			isOpen := len(f.approvals.opened) > 0
			f.approvals.mu.Unlock()
			if !isOpen || failedReads >= 2 {
				return nil
			}
			failedReads++
			if failedReads == 1 {
				close(released) // let the decision through; it arrives while reads fail
				return errors.New("network blip")
			}
			// wait until the decision has left the waiter, so it is ready at the next select
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				if _, _, ended := f.approvals.counts(); ended > 0 {
					break
				}
			}
			runtime.Gosched()
			return errors.New("network blip")
		}}
	}
	f.srv.NextRun(tdtfake.Script{Graph: graph(1, 0, 0)})
	out := f.run()
	f.want(out, "failed")
	if len(f.calls("POST", "/reject")) != 1 || len(f.calls("POST", "/cancel")) != 0 {
		t.Errorf("reject calls %d, cancel calls %d; want 1, 0", len(f.calls("POST", "/reject")), len(f.calls("POST", "/cancel")))
	}
}
