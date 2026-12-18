//go:build integration

package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// noticeRecorder stands in for notify.EnqueueStepApproval, which the notify
// task builds: it remembers what the engine asked to be announced.
type noticeRecorder struct {
	mu      sync.Mutex
	notices []notify.StepApprovalNotice
}

func (r *noticeRecorder) enqueue(_ context.Context, _ store.DBTX, n notify.StepApprovalNotice, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notices = append(r.notices, n)
	return nil
}

func (r *noticeRecorder) events() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, n := range r.notices {
		out = append(out, n.Event)
	}
	return out
}

// gateSteps are config, then an approval step, then the deploy that waits for it.
func gateSteps(approvers spec.Approvers, required int, expires time.Duration) []spec.Step {
	return []spec.Step{
		{Name: "config", Use: "copy-config", Group: "g"},
		{Name: "gate", Use: "approval", Approvers: &approvers, Required: required, Expires: expires, Needs: []spec.Need{{Step: "config"}}},
		{Name: "deploy", Use: "ecs-deploy", Group: "g", Needs: []spec.Need{{Step: "gate"}, {Step: "config", Scope: "service"}}},
	}
}

func approversNamed(users ...string) spec.Approvers { return spec.Approvers{Users: users} }

// gateHarness is a harness whose job has the approval step.
func gateHarness(t *testing.T, opts harnessOptions) (*harness, *noticeRecorder) {
	t.Helper()
	h := newHarness(t, opts)
	rec := &noticeRecorder{}
	h.eng.enqueueStepApproval = rec.enqueue
	return h, rec
}

// person makes another user with the given grants, in the named groups.
func (h *harness) person(name string, groups []string, actions ...string) auth.Principal {
	h.t.Helper()
	ctx := context.Background()
	user, err := store.CreateLocalUser(ctx, h.pool, name+"@example.com", name, "local", "")
	if err != nil {
		h.t.Fatal(err)
	}
	p := auth.Principal{UserID: user.ID, Email: user.Email, Name: name}
	for _, action := range actions {
		p.Grants = append(p.Grants, store.Grant{Action: action})
	}
	for _, name := range groups {
		group, err := store.CreateGroup(ctx, h.pool, name, false)
		if err != nil {
			h.t.Fatal(err)
		}
		if err := store.SetManualMembership(ctx, h.pool, user.ID, group.ID, true); err != nil {
			h.t.Fatal(err)
		}
	}
	return p
}

// atGate runs a run started by p up to the approval step: config has succeeded
// and the gate's request is open.
func (h *harness) atGate(p auth.Principal) (store.Run, store.StepApproval) {
	h.t.Helper()
	run := h.planned(p, "s1")
	if err := h.eng.Start(context.Background(), p, run.ID); err != nil {
		h.t.Fatalf("Start: %v", err)
	}
	h.expectState(run.ID, "running")
	h.pastRevalidation(run.ID)
	h.setLeg(h.stepLeg(run.ID, "config", "s1").ID, "succeeded")
	h.advance(run.ID)
	return run, h.gateApproval(run.ID)
}

func (h *harness) gateApproval(runID int64) store.StepApproval {
	h.t.Helper()
	list, err := store.StepApprovalsOfRun(context.Background(), h.pool, runID)
	if err != nil || len(list) != 1 {
		h.t.Fatalf("StepApprovalsOfRun(%d) = %v, %v; want one request", runID, list, err)
	}
	return list[0]
}

func (h *harness) gateLeg(runID int64) store.Leg { return h.stepLeg(runID, "gate", "") }

func (h *harness) decideStep(p auth.Principal, id int64, approve bool, comment string) error {
	return h.eng.DecideStepApproval(context.Background(), p, id, approve, comment)
}

func TestApprovalStepWaitsAndSucceedsWhenApproved(t *testing.T) {
	h, rec := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, 0)})
	run, ap := h.atGate(h.starter)

	if leg := h.gateLeg(run.ID); leg.State != legRunning || leg.RunnerID != "" {
		t.Fatalf("gate leg = %s on runner %q, want running with no runner", leg.State, leg.RunnerID)
	}
	if ap.State != store.StepApprovalOpen || ap.Required != 1 || ap.RequestedBy != h.starter.UserID || ap.AnnouncedAt == nil ||
		ap.Title != `Approve step "gate"` || !strings.Contains(ap.Summary, "config: 1 succeeded") ||
		!ap.ExpiresAt.Equal(h.clock.Now().Add(24*time.Hour)) {
		t.Errorf("request = %+v", ap)
	}
	if got := rec.events(); len(got) != 1 || got[0] != notify.StepApprovalRequested {
		t.Errorf("messages = %v, want the requested one", got)
	}
	if len(h.locks(run.ID)) == 0 {
		t.Error("the run holds no locks while it waits for the approval")
	}
	if deploy := h.stepLeg(run.ID, "deploy", "s1"); deploy.State != legPending {
		t.Errorf("deploy leg is %s while the gate waits, want pending", deploy.State)
	}
	h.advance(run.ID) // advancing again must not open a second request
	_ = h.gateApproval(run.ID)

	if err := h.decideStep(h.approver, ap.ID, true, "go"); err != nil {
		t.Fatalf("DecideStepApproval: %v", err)
	}
	if leg := h.gateLeg(run.ID); leg.State != legSucceeded {
		t.Errorf("gate leg = %s, want succeeded", leg.State)
	}
	if deploy := h.stepLeg(run.ID, "deploy", "s1"); deploy.State != legQueued {
		t.Errorf("deploy leg = %s, want queued right after the approval", deploy.State)
	}
	got := h.gateApproval(run.ID)
	if got.State != store.StepApprovalApproved || len(got.DecidedBy) != 1 || got.DecidedBy[0].UserID != h.approver.UserID || got.Comment != "go" {
		t.Errorf("decided request = %+v", got)
	}
	if events := rec.events(); len(events) != 2 || events[1] != notify.StepApprovalApproved || rec.notices[1].By != "approver" {
		t.Errorf("messages = %v", events)
	}
	if audits := h.audits("step_approval.approve"); len(audits) != 1 {
		t.Errorf("%d approve audit entries, want 1", len(audits))
	}
}

func TestApprovalStepRejectedFailsTheLeg(t *testing.T) {
	h, rec := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, 0)})
	run, ap := h.atGate(h.starter)

	if err := h.decideStep(h.approver, ap.ID, false, "not today"); err != nil {
		t.Fatal(err)
	}
	leg := h.gateLeg(run.ID)
	if leg.State != legFailed || leg.FailureShort != "rejected by approver: not today" {
		t.Errorf("gate leg = %s %q", leg.State, leg.FailureShort)
	}
	if deploy := h.stepLeg(run.ID, "deploy", "s1"); deploy.State != legSkipped {
		t.Errorf("deploy leg = %s, want skipped", deploy.State)
	}
	h.advance(run.ID) // the skipped deploy leg settles; the next advance ends the run
	if got := h.run(run.ID); !isFinalRunState(got.State) || len(h.locks(run.ID)) != 0 {
		t.Errorf("run is %s holding %d locks, want it ended and released", got.State, len(h.locks(run.ID)))
	}
	if events := rec.events(); events[len(events)-1] != notify.StepApprovalRejected {
		t.Errorf("messages = %v, want a rejected one last", events)
	}
	if len(h.audits("step_approval.reject")) != 1 {
		t.Error("no reject audit entry")
	}
}

func TestApprovalStepExpires(t *testing.T) {
	h, rec := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, 2*time.Hour)})
	run, ap := h.atGate(h.starter)

	h.eng.expireDueStepApprovals(context.Background())
	if h.gateApproval(run.ID).State != store.StepApprovalOpen {
		t.Fatal("the sweep expired a request before its time")
	}
	h.clock.Advance(2*time.Hour + time.Second)
	h.eng.expireDueStepApprovals(context.Background())

	got := h.gateApproval(run.ID)
	if got.State != store.StepApprovalExpired || got.DecidedAt == nil {
		t.Errorf("request = %+v, want expired", got)
	}
	if leg := h.gateLeg(run.ID); leg.State != legFailed || leg.FailureShort != "nobody approved within 2h0m0s" {
		t.Errorf("gate leg = %s %q", leg.State, leg.FailureShort)
	}
	if events := rec.events(); events[len(events)-1] != notify.StepApprovalExpired {
		t.Errorf("messages = %v, want an expired one last", events)
	}
	audits := h.audits("step_approval.expire")
	if len(audits) != 1 || audits[0].ActorID != nil {
		t.Errorf("expire audit = %+v, want one by the system", audits)
	}
	if err := h.decideStep(h.approver, ap.ID, true, ""); !errors.Is(err, ErrStepApprovalClosed) {
		t.Errorf("decide after the sweep = %v, want ErrStepApprovalClosed", err)
	}
}

func TestApprovalStepNeedsRequiredDistinctApprovers(t *testing.T) {
	h, rec := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com", "starter-approver@example.com"), 2, 0)})
	run, ap := h.atGate(h.starter)

	if err := h.decideStep(h.approver, ap.ID, true, "one"); err != nil {
		t.Fatal(err)
	}
	if h.gateApproval(run.ID).State != store.StepApprovalOpen || h.gateLeg(run.ID).State != legRunning {
		t.Fatal("one approval of two ended the request")
	}
	if err := h.decideStep(h.approver, ap.ID, true, "again"); !errors.Is(err, store.ErrAlreadyDecided) {
		t.Fatalf("the same person twice = %v, want store.ErrAlreadyDecided", err)
	}
	if h.gateApproval(run.ID).State != store.StepApprovalOpen {
		t.Fatal("the same person twice approved the request")
	}
	if err := h.decideStep(h.starterApprover, ap.ID, true, "two"); err != nil {
		t.Fatal(err)
	}
	got := h.gateApproval(run.ID)
	if got.State != store.StepApprovalApproved || len(got.DecidedBy) != 2 || got.DecidedBy[1].UserID != h.starterApprover.UserID {
		t.Errorf("request = %+v, want approved by both, the last approver last", got)
	}
	if h.gateLeg(run.ID).State != legSucceeded {
		t.Error("the gate leg did not succeed")
	}
	if events := rec.events(); events[len(events)-1] != notify.StepApprovalApproved || rec.notices[len(rec.notices)-1].By != "approver, starter-approver" {
		t.Errorf("approved message = %+v, want it to name every approver in order", rec.notices[len(rec.notices)-1])
	}
}

func TestStarterNeverApprovesStepEvenAsAdmin(t *testing.T) {
	h, _ := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("admin@example.com"), 0, 0)})
	run, ap := h.atGate(h.admin)

	err := h.decideStep(h.admin, ap.ID, true, "my own")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "you started this run") {
		t.Fatalf("admin approving their own run's step = %v, want ErrForbidden saying so", err)
	}
	if err := h.decideStep(h.admin, ap.ID, false, "my own"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("admin rejecting their own run's step = %v, want ErrForbidden", err)
	}
	if h.gateApproval(run.ID).State != store.StepApprovalOpen {
		t.Error("the request is no longer open")
	}
}

func TestFromNarrowsAndDoesNotWiden(t *testing.T) {
	h, _ := gateHarness(t, harnessOptions{steps: gateSteps(spec.Approvers{Groups: []string{"reviewers"}, Users: []string{"named@example.com"}}, 0, 0)})
	named := h.person("named", nil) // named by email, holds no approve grant
	member := h.person("member", []string{"Reviewers"}, "approve")
	_, ap := h.atGate(h.starter)

	if err := h.decideStep(named, ap.ID, true, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("named but without the approve grant = %v, want ErrForbidden (from never widens)", err)
	}
	if err := h.decideStep(h.approver, ap.ID, true, ""); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "not named") {
		t.Errorf("approve grant but not named = %v, want ErrForbidden (from narrows)", err)
	}
	if err := h.decideStep(h.admin, ap.ID, true, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("an administrator who is not named = %v, want ErrForbidden (from binds administrators)", err)
	}
	if err := h.decideStep(member, ap.ID, true, "ok"); err != nil {
		t.Errorf("member of a named group with the grant = %v, want allowed", err)
	}
}

func TestStepApprovalViewsSayWhoMayDecide(t *testing.T) {
	h, _ := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, 0)})
	run, ap := h.atGate(h.starterApprover)
	ctx := context.Background()

	views, err := h.eng.StepApprovalsOfRun(ctx, h.approver, run.ID)
	if err != nil || len(views) != 1 || !views[0].MayDecide || views[0].Reason != "" || views[0].RequestedBy != "starter-approver" ||
		views[0].Step != "gate" || views[0].Environment != testEnvironment || views[0].Votes == nil {
		t.Fatalf("approver's view = %+v, %v", views, err)
	}
	views, _ = h.eng.StepApprovalsOfRun(ctx, h.starterApprover, run.ID)
	if views[0].MayDecide || !strings.Contains(views[0].Reason, "started this run") {
		t.Errorf("starter's view = %+v", views[0])
	}
	views, _ = h.eng.StepApprovalsOfRun(ctx, h.stranger, run.ID)
	if views[0].MayDecide || views[0].Reason == "" {
		t.Errorf("stranger's view = %+v", views[0])
	}
	readOnly := h.approver
	readOnly.Token = &auth.TokenScope{ReadOnly: true}
	views, _ = h.eng.StepApprovalsOfRun(ctx, readOnly, run.ID)
	if views[0].MayDecide || !strings.Contains(views[0].Reason, "read-only") {
		t.Errorf("read-only token's view = %+v, want it refused with a read-only reason", views[0])
	}
	open, err := h.eng.OpenStepApprovals(ctx, h.approver)
	if err != nil || len(open) != 1 || open[0].ID != ap.ID {
		t.Errorf("open approvals = %+v, %v", open, err)
	}
	if err := h.decideStep(h.approver, ap.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	views, _ = h.eng.StepApprovalsOfRun(ctx, h.approver, run.ID)
	if views[0].State != store.StepApprovalApproved || views[0].MayDecide || len(views[0].Votes) != 1 || len(views[0].DecidedBy) != 1 {
		t.Errorf("decided view = %+v", views[0])
	}
	if open, _ = h.eng.OpenStepApprovals(ctx, h.approver); len(open) != 0 {
		t.Errorf("open approvals after the decision = %+v", open)
	}
}

func TestStepApprovalViewOfAnOverdueRequestSaysItExpired(t *testing.T) {
	h, _ := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, 2*time.Hour)})
	run, _ := h.atGate(h.starter)
	h.clock.Advance(2*time.Hour + time.Second) // the sweep has not run: the request is still open

	views, err := h.eng.StepApprovalsOfRun(context.Background(), h.approver, run.ID)
	if err != nil || len(views) != 1 {
		t.Fatalf("views = %+v, %v", views, err)
	}
	if views[0].State != store.StepApprovalOpen || views[0].MayDecide || views[0].Reason != "The request has expired." {
		t.Errorf("view = %+v, want open, not decidable, with the expired reason", views[0])
	}
}

func TestRunCancelCancelsOpenStepApprovals(t *testing.T) {
	h, _ := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, 0)})
	run, ap := h.atGate(h.starter)
	// A runner's own request on a leg it holds: the run's cancel ends it too.
	configLeg := h.stepLeg(run.ID, "config", "s1")
	held, err := store.OpenStepApproval(context.Background(), h.pool, store.StepApproval{
		RunID: run.ID, LegID: configLeg.ID, Key: "apply", StepName: "config", ApproverUsers: []string{"approver@example.com"},
		RequestedBy: h.starter.UserID, ExpiresAt: h.clock.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{ap.ID, held.ID} {
		got, err := store.GetStepApproval(context.Background(), h.pool, id)
		if err != nil || got.State != store.StepApprovalCancelled {
			t.Errorf("request %d = %+v, %v; want cancelled", id, got, err)
		}
	}
	if leg := h.gateLeg(run.ID); leg.State != legCancelled {
		t.Errorf("gate leg = %s, want cancelled", leg.State)
	}
	if err := h.decideStep(h.approver, ap.ID, true, ""); !errors.Is(err, ErrStepApprovalClosed) {
		t.Errorf("decide on a cancelled request = %v, want ErrStepApprovalClosed", err)
	}
}

func TestDecideAfterExpiryExpires(t *testing.T) {
	h, rec := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, time.Hour)})
	run, ap := h.atGate(h.starter)
	h.clock.Advance(time.Hour)

	err := h.decideStep(h.approver, ap.ID, true, "late")
	if !errors.Is(err, ErrStepApprovalClosed) {
		t.Fatalf("decide after the expiry = %v, want ErrStepApprovalClosed", err)
	}
	got := h.gateApproval(run.ID)
	if got.State != store.StepApprovalExpired {
		t.Errorf("request is %s, want expired by the late decision itself", got.State)
	}
	if votes, _ := store.StepApprovalVotes(context.Background(), h.pool, ap.ID); len(votes) != 0 {
		t.Errorf("%d votes recorded after the expiry", len(votes))
	}
	if leg := h.gateLeg(run.ID); leg.State != legFailed {
		t.Errorf("gate leg = %s, want failed", leg.State)
	}
	if events := rec.events(); events[len(events)-1] != notify.StepApprovalExpired {
		t.Errorf("messages = %v", events)
	}
}

func TestConcurrentApproveAndRejectOneWins(t *testing.T) {
	h, _ := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com", "starter-approver@example.com"), 0, 0)})
	run, ap := h.atGate(h.starter)

	results := make([]error, 2)
	var wg sync.WaitGroup
	for i, c := range []struct {
		p       auth.Principal
		approve bool
	}{{h.approver, true}, {h.starterApprover, false}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = h.decideStep(c.p, ap.ID, c.approve, "")
		}()
	}
	wg.Wait()
	wins, closed := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, ErrStepApprovalClosed):
			closed++
		default:
			t.Fatalf("unexpected error %v", err)
		}
	}
	if wins != 1 || closed != 1 {
		t.Fatalf("results %v: wins=%d closed=%d, want one each", results, wins, closed)
	}
	got := h.gateApproval(run.ID)
	if got.State != store.StepApprovalApproved && got.State != store.StepApprovalRejected {
		t.Errorf("request is %s", got.State)
	}
	if want := map[string]string{store.StepApprovalApproved: legSucceeded, store.StepApprovalRejected: legFailed}[got.State]; h.gateLeg(run.ID).State != want {
		t.Errorf("gate leg is %s for a %s request", h.gateLeg(run.ID).State, got.State)
	}
}

func TestJobApprovalFromNarrowsJobApproval(t *testing.T) {
	from := []spec.ApprovalFrom{{Labels: []string{testLabel}, Approvers: spec.Approvers{Groups: []string{"Release"}, Users: []string{"named@example.com"}}}}
	h := newHarness(t, harnessOptions{approvalFor: []string{testLabel}, approvalFrom: from})
	named := h.person("named", nil, "approve")
	member := h.person("member", []string{"release"}, "approve")
	run := h.waitingRun(h.starter, "s1")

	err := h.eng.Approve(context.Background(), h.approver, run.ID, run.ManifestID, "")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "approval.from") {
		t.Fatalf("approve by someone with the grant who is not named = %v, want ErrForbidden naming approval.from", err)
	}
	if err := h.eng.Approve(context.Background(), h.admin, run.ID, run.ManifestID, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("approve by an unnamed administrator = %v, want ErrForbidden", err)
	}
	h.expectState(run.ID, "waiting_approval")
	// Rejecting keeps the permission rule it had.
	if err := h.eng.Reject(context.Background(), h.approver, run.ID, "no"); err != nil {
		t.Errorf("reject by the unnamed approver = %v, want allowed", err)
	}

	run = h.waitingRun(h.starter, "s2")
	if err := h.eng.Approve(context.Background(), member, run.ID, run.ManifestID, ""); err != nil {
		t.Errorf("approve by a member of a named group = %v", err)
	}
	run = h.waitingRun(h.starter, "s3")
	if err := h.eng.Approve(context.Background(), named, run.ID, run.ManifestID, ""); err != nil {
		t.Errorf("approve by the person named by email = %v", err)
	}
}

func TestJobApprovalFromStarterNeverApproves(t *testing.T) {
	from := []spec.ApprovalFrom{{Approvers: spec.Approvers{Users: []string{"starter-approver@example.com", "admin@example.com"}}}} // no labels: every label
	h := newHarness(t, harnessOptions{approvalFor: []string{testLabel}, approvalFrom: from})

	run := h.waitingRun(h.starterApprover, "s1")
	if err := h.eng.Approve(context.Background(), h.starterApprover, run.ID, run.ManifestID, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("a named starter approving their own run = %v, want ErrForbidden", err)
	}
	run = h.waitingRun(h.admin, "s2")
	if err := h.eng.Approve(context.Background(), h.admin, run.ID, run.ManifestID, ""); !errors.Is(err, ErrForbidden) {
		t.Errorf("a named administrator starting and approving their own run = %v, want ErrForbidden", err)
	}
	h.expectState(run.ID, "waiting_approval")
	if err := h.eng.Approve(context.Background(), h.starterApprover, run.ID, run.ManifestID, ""); err != nil {
		t.Errorf("a named person approving someone else's run = %v, want allowed", err)
	}
}

func TestSweepAnnouncesRunnerOpenedRequestsOnce(t *testing.T) {
	h, rec := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, 0), slackChannel: "#deploys"})
	run, _ := h.atGate(h.starter)
	configLeg := h.stepLeg(run.ID, "config", "s1")
	opened, err := store.OpenStepApproval(context.Background(), h.pool, store.StepApproval{
		RunID: run.ID, LegID: configLeg.ID, Key: "apply", StepName: "config", ApproverUsers: []string{"approver@example.com"},
		RequestedBy: h.starter.UserID, ExpiresAt: h.clock.Now().Add(time.Hour),
	})
	if err != nil || opened.AnnouncedAt != nil {
		t.Fatalf("runner-opened request = %+v, %v", opened, err)
	}
	before := len(rec.events())

	h.eng.announceStepApprovals(context.Background())
	h.eng.announceStepApprovals(context.Background())
	if got := rec.events()[before:]; len(got) != 1 || got[0] != notify.StepApprovalRequested {
		t.Fatalf("messages after two sweeps = %v, want one requested message", got)
	}
	if n := rec.notices[before]; n.Approval.ID != opened.ID || n.Channel != "#deploys" || n.Job != "Release" || n.Environment != testEnvironment {
		t.Errorf("notice = %+v", n)
	}
	if got, _ := store.GetStepApproval(context.Background(), h.pool, opened.ID); got.AnnouncedAt == nil {
		t.Error("the request was not marked announced")
	}
}

// A rejected approval step is not a service: the finished message counts the
// services only, and names the step as what failed.
func TestRejectedApprovalStepIsNamedByStepInTheFinishedMessage(t *testing.T) {
	h, _ := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, 0), slackChannel: testSlackChannel})
	run, ap := h.atGate(h.starter)
	if err := h.decideStep(h.approver, ap.ID, false, "not today"); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)

	var finished string
	for _, m := range h.notifications(run.ID) {
		if m.Kind == "finished" {
			finished = m.Text
		}
	}
	if finished == "" {
		t.Fatalf("no finished message among %v", kindsOf(h.notifications(run.ID)))
	}
	if !strings.Contains(finished, "0 of 1 services") || !strings.Contains(finished, "gate") {
		t.Errorf("finished message %q: want the one service counted and the gate named", finished)
	}
}

func TestRerunDoesNotPutTheApprovalStepInTheSelection(t *testing.T) {
	h, _ := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, 0)})
	run, ap := h.atGate(h.starter)
	if err := h.decideStep(h.approver, ap.ID, false, "not today"); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	h.expectState(run.ID, "partially_succeeded")

	_, _, sel, err := h.eng.RerunSelection(context.Background(), h.starter, run.ID)
	if err != nil {
		t.Fatalf("RerunSelection: %v", err)
	}
	for _, choice := range sel {
		if _, bad := choice.Services[""]; bad {
			t.Errorf("selection %+v has a service with an empty name", sel)
		}
	}
}

func TestRerunRefusesARunWhoseOnlyFailureIsTheApprovalStep(t *testing.T) {
	// The deploy after the gate succeeded in this run, so only the gate did not.
	h, _ := gateHarness(t, harnessOptions{steps: gateSteps(approversNamed("approver@example.com"), 0, 0)})
	run, ap := h.atGate(h.starter)
	if err := h.decideStep(h.approver, ap.ID, false, "not today"); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	h.expectState(run.ID, "partially_succeeded")
	h.setLeg(h.stepLeg(run.ID, "deploy", "s1").ID, "succeeded")
	h.setLeg(h.stepLeg(run.ID, "config", "s1").ID, "succeeded")

	_, _, _, err := h.eng.RerunSelection(context.Background(), h.starter, run.ID)
	if !errors.Is(err, ErrWrongState) || !strings.Contains(err.Error(), "only the approval step gate did not succeed; start a new run") {
		t.Fatalf("RerunSelection error = %v, want a refusal naming the gate", err)
	}
}
