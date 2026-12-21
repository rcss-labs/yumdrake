package api

import (
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

var blockersNow = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

func blockerOfKind(t *testing.T, view runBlockersView, kind string) blockerView {
	t.Helper()
	for _, b := range view.Blockers {
		if b.Kind == kind {
			return b
		}
	}
	t.Fatalf("no %q blocker in %+v", kind, view.Blockers)
	return blockerView{}
}

func hasBlockerKind(view runBlockersView, kind string) bool {
	for _, b := range view.Blockers {
		if b.Kind == kind {
			return true
		}
	}
	return false
}

func TestBlockersOfAFinishedRunAreEmpty(t *testing.T) {
	in := blockersInput{Run: store.Run{ID: 5, State: "succeeded", StateChangedAt: blockersNow.Add(-time.Hour)}}
	view := computeBlockers(in, blockersNow)
	if view.Blockers == nil || len(view.Blockers) != 0 {
		t.Fatalf("blockers = %#v, want an empty list", view.Blockers)
	}
	if view.InStateSeconds != 3600 {
		t.Errorf("in_state_seconds = %d, want 3600", view.InStateSeconds)
	}
}

func TestBlockersNameTheLockHolderAndTheResourcesInTheWay(t *testing.T) {
	changed := blockersNow.Add(-10 * time.Minute)
	in := blockersInput{
		Run: store.Run{ID: 7, State: "queued", WaitReason: "waiting for run #3", StateChangedAt: changed,
			LockResources: []string{"env/prod", "svc/api"}},
		Waits: []store.RunWait{{Kind: store.WaitLock, Reason: "waiting for run #3", StartedAt: changed}},
		Locks: []store.HeldLock{{Resource: "svc/api", RunID: 3}, {Resource: "svc/web", RunID: 3}, {Resource: "env/prod", RunID: 9}},
	}
	b := blockerOfKind(t, computeBlockers(in, blockersNow), "lock")
	if b.BlockingRunID == nil || *b.BlockingRunID != 3 {
		t.Fatalf("blocking_run_id = %v, want 3", b.BlockingRunID)
	}
	if len(b.Resources) != 1 || b.Resources[0] != "svc/api" {
		t.Errorf("resources = %v, want [svc/api] (what run 3 holds that this run needs)", b.Resources)
	}
	if b.Since == nil || !b.Since.Equal(changed) {
		t.Errorf("since = %v, want %v", b.Since, changed)
	}
}

func TestBlockersOfAnApprovalNameApproversAndExpiry(t *testing.T) {
	requested := blockersNow.Add(-time.Hour)
	expires := blockersNow.Add(23 * time.Hour)
	in := blockersInput{
		Run:      store.Run{ID: 8, State: "waiting_approval", Label: "prod", StateChangedAt: requested},
		Approval: &store.Approval{RequestedAt: requested, ExpiresAt: expires},
		ApprovalFrom: &spec.ApprovalFrom{Approvers: spec.Approvers{
			Groups: []string{"release-managers"}, Users: []string{"a@example.com"},
		}},
	}
	b := blockerOfKind(t, computeBlockers(in, blockersNow), "approval")
	if b.Approvers == nil || len(b.Approvers.Groups) != 1 || b.Approvers.Groups[0] != "release-managers" || b.Approvers.Users[0] != "a@example.com" {
		t.Errorf("approvers = %+v", b.Approvers)
	}
	if b.ExpiresAt == nil || !b.ExpiresAt.Equal(expires) {
		t.Errorf("expires_at = %v, want %v", b.ExpiresAt, expires)
	}
	if b.Rule == "" {
		t.Error("rule is empty: it must say in words who may approve")
	}
}

func TestBlockersOfAnApprovalWithoutNamedApproversSayAnyoneWithTheGrant(t *testing.T) {
	in := blockersInput{
		Run:      store.Run{ID: 8, State: "waiting_approval", Label: "prod", StateChangedAt: blockersNow},
		Approval: &store.Approval{RequestedAt: blockersNow, ExpiresAt: blockersNow.Add(time.Hour)},
	}
	b := blockerOfKind(t, computeBlockers(in, blockersNow), "approval")
	if b.Approvers != nil {
		t.Errorf("approvers = %+v, want none named", b.Approvers)
	}
	if b.Rule == "" {
		t.Error("rule is empty")
	}
}

func TestBlockersReportAClosedChangeWindowWithItsNextOpening(t *testing.T) {
	next := blockersNow.Add(5 * time.Hour)
	in := blockersInput{
		Run: store.Run{ID: 9, State: "queued", StateChangedAt: blockersNow},
		ChangeWindow: &changeWindowStatusView{Governed: true, Open: false, NextOpensAt: &next,
			Windows: []changeWindowRef{{Name: "weekday-nights", Description: "Mon-Fri 22:00-04:00"}}},
	}
	b := blockerOfKind(t, computeBlockers(in, blockersNow), "change_window")
	if b.NextOpensAt == nil || !b.NextOpensAt.Equal(next) {
		t.Errorf("next_opens_at = %v, want %v", b.NextOpensAt, next)
	}
	open := in
	open.ChangeWindow = &changeWindowStatusView{Governed: true, Open: true}
	if hasBlockerKind(computeBlockers(open, blockersNow), "change_window") {
		t.Error("an open window is not a blocker")
	}
}

func TestBlockersReportAFreezeAndCapacityFromTheWaitReason(t *testing.T) {
	freeze := store.Freeze{Environment: "prod", Reason: "holiday freeze", ExpiresAt: blockersNow.Add(48 * time.Hour)}
	frozen := computeBlockers(blockersInput{
		Run:     store.Run{ID: 1, State: "queued", WaitReason: "frozen: holiday freeze", Environment: "prod", StateChangedAt: blockersNow},
		Freezes: []store.Freeze{freeze},
	}, blockersNow)
	if b := blockerOfKind(t, frozen, "freeze"); b.ExpiresAt == nil || !b.ExpiresAt.Equal(freeze.ExpiresAt) {
		t.Errorf("freeze expires_at = %v", b.ExpiresAt)
	}
	capacity := computeBlockers(blockersInput{
		Run: store.Run{ID: 1, State: "running", WaitReason: "waiting for capacity in prod", StateChangedAt: blockersNow},
	}, blockersNow)
	if b := blockerOfKind(t, capacity, "capacity"); b.Summary != "waiting for capacity in prod" {
		t.Errorf("capacity summary = %q", b.Summary)
	}
}

func TestBlockersNoRunnerWhenLegsAreQueuedAndNoRunnerIsActive(t *testing.T) {
	queued := blockersNow.Add(-90 * time.Second)
	in := blockersInput{
		Run:             store.Run{ID: 2, State: "running", StateChangedAt: queued},
		Legs:            []store.Leg{{ID: 1, Kind: "step", State: "queued", QueuedAt: &queued}},
		RunnerGoneAfter: 90 * time.Second,
		LegsAhead:       4,
		QueuedLegs:      5,
		OldestQueued:    &queued,
	}
	view := computeBlockers(in, blockersNow)
	blockerOfKind(t, view, "no_runner")
	if view.LegsAhead != 4 || view.QueuedLegs != 5 || view.RunnerGoneAfterSeconds != 90 {
		t.Errorf("legs_ahead=%d queued_legs=%d runner_gone_after_seconds=%d", view.LegsAhead, view.QueuedLegs, view.RunnerGoneAfterSeconds)
	}

	busy := in
	busy.Runners = []runnerView{{ID: "r1", Concurrency: 2, Busy: 2, LastSeenAt: blockersNow}}
	busy.FreeSlots = 0
	view = computeBlockers(busy, blockersNow)
	if hasBlockerKind(view, "no_runner") {
		t.Error("a runner is active: not no_runner")
	}
	blockerOfKind(t, view, "capacity")
	if len(view.Runners) != 1 {
		t.Errorf("runners = %d, want 1", len(view.Runners))
	}
}

func TestBlockersSilentStepReportsSecondsSinceTheLastLogLine(t *testing.T) {
	started := blockersNow.Add(-time.Hour)
	lastLog := blockersNow.Add(-1500 * time.Second)
	lease := blockersNow.Add(30 * time.Second)
	stepID := int64(11)
	in := blockersInput{
		Run:   store.Run{ID: 3, State: "running", StateChangedAt: started},
		Steps: []store.RunStep{{ID: stepID, Name: "deploy", Use: "ecs-deploy"}},
		Legs: []store.Leg{{ID: 21, StepID: &stepID, Kind: "step", Service: "api", State: "running", RunnerID: "r1",
			StartedAt: &started, LeaseUntil: &lease, LeaseExpiries: 2}},
		LastLogAt: map[int64]time.Time{21: lastLog},
		Runners:   []runnerView{{ID: "r1", Concurrency: 2, Busy: 1, LastSeenAt: blockersNow.Add(-5 * time.Second)}},
	}
	b := blockerOfKind(t, computeBlockers(in, blockersNow), "silent_step")
	if b.Step != "deploy" || b.Service != "api" || b.RunnerID != "r1" {
		t.Errorf("step/service/runner = %q/%q/%q", b.Step, b.Service, b.RunnerID)
	}
	if b.SilentSeconds == nil || *b.SilentSeconds != 1500 {
		t.Errorf("silent_seconds = %v, want 1500", b.SilentSeconds)
	}
	if b.LeaseExpiries != 2 || b.LeaseUntil == nil || b.RunnerLastSeenAt == nil {
		t.Errorf("lease_expiries=%d lease_until=%v runner_last_seen_at=%v", b.LeaseExpiries, b.LeaseUntil, b.RunnerLastSeenAt)
	}

	noLog := in
	noLog.LastLogAt = nil
	b = blockerOfKind(t, computeBlockers(noLog, blockersNow), "silent_step")
	if b.SilentSeconds == nil || *b.SilentSeconds != 3600 || b.LastLogAt != nil {
		t.Errorf("without log lines silence counts from the start: silent_seconds=%v last_log_at=%v", b.SilentSeconds, b.LastLogAt)
	}
}

func TestBlockersRetryWaveStepApprovalAndChildRun(t *testing.T) {
	retryAt := blockersNow.Add(2 * time.Minute)
	stepID, jobStepID, waveStepID := int64(1), int64(2), int64(3)
	finished := blockersNow.Add(-10 * time.Second)
	in := blockersInput{
		Run: store.Run{ID: 4, State: "running", StateChangedAt: blockersNow.Add(-time.Hour)},
		Steps: []store.RunStep{
			{ID: stepID, Name: "migrate", Use: "ecs-run-task"},
			{ID: jobStepID, Name: "child", Use: "run-job"},
			{ID: waveStepID, Name: "rollout", Use: "ecs-deploy", BatchSize: 1, BatchWait: time.Minute},
		},
		Legs: []store.Leg{
			{ID: 1, StepID: &stepID, Kind: "step", Service: "db", State: "pending", Try: 2, RetryAt: &retryAt},
			{ID: 2, StepID: &jobStepID, Kind: "step", State: "running"},
			{ID: 3, StepID: &waveStepID, Kind: "step", Service: "a", State: "succeeded", Batch: 1, FinishedAt: &finished},
			{ID: 4, StepID: &waveStepID, Kind: "step", Service: "b", State: "pending", Batch: 2},
		},
		StepApprovals: []store.StepApproval{{LegID: 99, StepName: "gate", ApproverGroups: []string{"ops"}, Required: 2, ExpiresAt: blockersNow.Add(time.Hour)}},
		Children:      []startedRunView{{Step: "child", Visible: true, Run: 40, State: "queued"}},
	}
	view := computeBlockers(in, blockersNow)
	if b := blockerOfKind(t, view, "retry_wait"); b.ResumesAt == nil || !b.ResumesAt.Equal(retryAt) || b.Step != "migrate" {
		t.Errorf("retry_wait = %+v", b)
	}
	if b := blockerOfKind(t, view, "wave_wait"); b.ResumesAt == nil || b.Step != "rollout" {
		t.Errorf("wave_wait = %+v", b)
	}
	if b := blockerOfKind(t, view, "step_approval"); b.Step != "gate" || b.Required != 2 || b.Approvers == nil || b.Approvers.Groups[0] != "ops" {
		t.Errorf("step_approval = %+v", b)
	}
	if b := blockerOfKind(t, view, "child_run"); b.ChildRunID == nil || *b.ChildRunID != 40 {
		t.Errorf("child_run = %+v", b)
	}
}

func TestBlockersDoNotNameAChildRunTheViewerMayNotLookInto(t *testing.T) {
	jobStepID := int64(2)
	in := blockersInput{
		Run:      store.Run{ID: 4, State: "running", StateChangedAt: blockersNow},
		Steps:    []store.RunStep{{ID: jobStepID, Name: "child", Use: "run-job"}},
		Legs:     []store.Leg{{ID: 2, StepID: &jobStepID, Kind: "step", State: "running"}},
		Children: []startedRunView{{Step: "child", Visible: false}},
	}
	b := blockerOfKind(t, computeBlockers(in, blockersNow), "child_run")
	if b.ChildRunID != nil || strings.Contains(b.Summary, "#") {
		t.Errorf("child_run names a run the viewer may not see: %+v", b)
	}
}

func TestBlockersCancellingReconcilingAndPlannedStates(t *testing.T) {
	stepID := int64(1)
	cancelling := computeBlockers(blockersInput{
		Run:   store.Run{ID: 1, State: "cancelling", StateChangedAt: blockersNow},
		Steps: []store.RunStep{{ID: stepID, Name: "deploy"}},
		Legs:  []store.Leg{{ID: 1, StepID: &stepID, Kind: "step", Service: "api", State: "running", CancelRequested: true}},
	}, blockersNow)
	blockerOfKind(t, cancelling, "cancelling")
	blockerOfKind(t, computeBlockers(blockersInput{Run: store.Run{ID: 1, State: "needs_reconciliation", StateChangedAt: blockersNow}}, blockersNow), "needs_reconciliation")
	blockerOfKind(t, computeBlockers(blockersInput{Run: store.Run{ID: 1, State: "planned", StateChangedAt: blockersNow}}, blockersNow), "planned_not_started")
}
