package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// ViaRunJob is the via of a run that a run-job leg started.
const ViaRunJob = "run-job"

// childStates reads how the run of each running run-job leg stands.
func (e *Engine) childStates(ctx context.Context, tx pgx.Tx, steps []store.RunStep, legs []store.Leg) (map[int64]ChildState, error) {
	useOf := make(map[int64]string, len(steps))
	for _, s := range steps {
		useOf[s.ID] = s.Use
	}
	var states map[int64]ChildState
	for _, l := range legs {
		if l.Kind != "step" || l.State != legRunning || l.StepID == nil || useOf[*l.StepID] != "run-job" {
			continue
		}
		child, found, err := store.ChildOfLeg(ctx, tx, l.ID)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		if states == nil {
			states = map[int64]ChildState{}
		}
		states[l.ID] = ChildState{RunID: child.ID, Job: child.JobID, State: child.State, EndReason: child.EndReason}
	}
	return states, nil
}

// startChildLeg carries out a ready run-job leg: it creates the run the leg
// waits for and records its id on the leg, in the decision's transaction. The
// parent's row is locked, the leg moves from pending to running only once and
// the child's link to the leg is unique, so two orchestrators advancing at once
// create one child, and a restart or takeover finds the one that exists.
//
// The child is made from what the parent pinned when it was created: the job
// definition, the selection and the inputs of its tree entry, the inventory
// snapshot the parent was planned against and the child's plan inside the
// parent's approved plan. The job files, the active inventory and the versions as
// they are now are never read.
func (e *Engine) startChildLeg(ctx context.Context, tx pgx.Tx, run store.Run, steps []store.RunStep, leg store.Leg, o *outcome, now time.Time) error {
	var step store.RunStep
	for _, s := range steps {
		if leg.StepID != nil && s.ID == *leg.StepID {
			step = s
		}
	}
	fail := func(reason string) error {
		if err := store.SettleLeg(ctx, tx, leg.ID, legFailed, reason, now); err != nil {
			return ignoreLegMoved(err)
		}
		o.runChanged = true
		return store.AppendLegLine(ctx, tx, run.ID, leg.ID, "error", reason+".", now)
	}
	if _, found, err := store.ChildOfLeg(ctx, tx, leg.ID); err != nil || found {
		return err // one child per leg
	}
	child, problem, err := e.pinnedChildRun(ctx, tx, run, step)
	if err != nil {
		return err
	}
	if problem != "" {
		return fail(problem)
	}
	if err := store.StartChildLeg(ctx, tx, leg.ID, now); err != nil {
		return ignoreLegMoved(err)
	}
	child.run.StartedByLegID = &leg.ID
	created, err := store.InsertRun(ctx, tx, child.run, child.steps, child.legs)
	if err != nil {
		return fmt.Errorf("start run of job %s for leg %d: %w", child.run.JobID, leg.ID, err)
	}
	// The run's own number takes the place of {run}, which the pinned plan kept as a
	// token. Only this run's own part: the plans of the jobs it starts keep the token
	// until their runs are created, so each gets its own number.
	below := child.plan.Children
	child.plan.Children = nil
	raw, err := json.Marshal(child.plan)
	if err != nil {
		return fmt.Errorf("encode the plan of run %d: %w", created.ID, err)
	}
	raw = bytes.ReplaceAll(raw, []byte(ChildRunToken), []byte(strconv.FormatInt(created.ID, 10)))
	child.plan = manifest.Manifest{}
	if err := json.Unmarshal(raw, &child.plan); err != nil {
		return fmt.Errorf("decode the plan of run %d: %w", created.ID, err)
	}
	child.plan.Children = below
	child.plan.RunID = created.ID
	if child.plan, err = rebaseOnTree(ctx, tx, run, child.plan); err != nil {
		return err
	}
	child.plan.ID = manifest.Identity(child.plan)
	if raw, err = json.Marshal(child.plan); err != nil {
		return fmt.Errorf("encode the plan of run %d: %w", created.ID, err)
	}
	if err := store.SetManifest(ctx, tx, created.ID, raw, child.plan.ID); err != nil {
		return err
	}
	// The resolve leg of a run that was planned with its parent is already
	// settled: its result is the plan.
	if _, err := store.InsertLeg(ctx, tx, store.Leg{RunID: created.ID, Kind: "resolve", State: legSucceeded, Result: raw, QueuedAt: &now, StartedAt: &now, FinishedAt: &now}); err != nil {
		return err
	}
	line := fmt.Sprintf("Run started by step %s of run #%d for %s in %s; its plan is the one approved with run #%d.", step.Name, run.ID, created.JobID, created.Environment, run.ID)
	if err := store.AppendRunLine(ctx, tx, created.ID, "info", line, now); err != nil {
		return err
	}
	if err := audit.Record(ctx, tx, nil, now, audit.Event{Action: "run.create", TargetType: "run", TargetID: fmt.Sprint(created.ID),
		Detail: map[string]any{"job_id": created.JobID, "environment": created.Environment, "via": ViaRunJob, "started_by_run": run.ID, "step": step.Name, "requested_by": run.RequestedBy}}); err != nil {
		return err
	}
	if err := store.AppendLegLine(ctx, tx, run.ID, leg.ID, "info", fmt.Sprintf("Started a run of job %s; waiting for it.", created.JobID), now); err != nil {
		return err
	}
	o.runChanged = true
	o.extraRuns = append(o.extraRuns, created.ID)
	// The new run is queued and, under the parent's locks, runs at once.
	fresh, err := store.GetRun(ctx, tx, created.ID)
	if err != nil {
		return err
	}
	return e.advanceLocked(ctx, tx, fresh, o)
}

// pinnedChild is a child run as it will be stored.
type pinnedChild struct {
	run   store.Run
	steps []store.RunStep
	legs  []store.Leg
	plan  manifest.Manifest
}

// pinnedChildRun builds the run for a run-job step from what the run pinned.
// problem says in words why it cannot be carried out (the leg then fails with
// it); err is a failure to read the database.
func (e *Engine) pinnedChildRun(ctx context.Context, tx pgx.Tx, parent store.Run, step store.RunStep) (child pinnedChild, problem string, err error) {
	tree, treeErr := DecodeTree(parent.Tree)
	planned, found := ChildNamed(tree, step.Name)
	if treeErr != nil || !found {
		return pinnedChild{}, "the run's plan does not hold the job this step starts", nil
	}
	var approved manifest.Manifest
	if len(parent.Manifest) == 0 || json.Unmarshal(parent.Manifest, &approved) != nil {
		return pinnedChild{}, "the run has no plan to start the job from", nil
	}
	plan, found := approved.Child(step.Name)
	if !found {
		return pinnedChild{}, fmt.Sprintf("the approved plan holds no plan for job %s", planned.Job), nil
	}
	snapshot, err := store.SnapshotByID(ctx, tx, parent.InventorySnapshotID)
	if errors.Is(err, store.ErrNotFound) {
		return pinnedChild{}, "the inventory the run was planned against is no longer kept", nil
	}
	if err != nil {
		return pinnedChild{}, "", err
	}
	var inventory spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
		return pinnedChild{}, "the inventory the run was planned against cannot be read", nil
	}
	var job spec.Job
	if err := json.Unmarshal(planned.JobSnapshot, &job); err != nil {
		return pinnedChild{}, fmt.Sprintf("the pinned definition of job %s cannot be read", planned.Job), nil
	}
	built, problems := BuildWithInputs(job, inventory, parent.Environment, planned.Selection, planned.Inputs)
	if len(problems) > 0 {
		messages := make([]string, len(problems))
		for i, p := range problems {
			messages[i] = p.Message
		}
		return pinnedChild{}, fmt.Sprintf("the pinned plan of job %s can no longer be carried out: %s", planned.Job, strings.Join(messages, "; ")), nil
	}
	selection, err := json.Marshal(planned.Selection)
	if err != nil {
		return pinnedChild{}, "", fmt.Errorf("encode selection: %w", err)
	}
	skipped, err := json.Marshal(built.Skipped)
	if err != nil || built.Skipped == nil {
		skipped = []byte("[]")
	}
	foreign, err := ForeignChangesOfWithInputs(job, inventory, parent.Environment, planned.Selection, planned.Inputs)
	if err != nil {
		return pinnedChild{}, fmt.Sprintf("the pinned plan of job %s can no longer be carried out: %v", planned.Job, err), nil
	}
	// The child's resolve leg is the first of its legs and is added once its plan
	// is stored; the others point at the steps by index.
	legs := built.Legs[1:]
	run := store.Run{
		Kind: "deploy", SkippedSteps: skipped, JobSourceID: planned.JobSourceID, JobID: job.ID, JobSnapshot: planned.JobSnapshot,
		InventoryCommit: parent.InventoryCommit, JobCommit: planned.JobCommit, InventorySnapshotID: parent.InventorySnapshotID,
		Environment: parent.Environment, Label: parent.Label, AWSAccount: parent.AWSAccount, FolderID: planned.FolderID,
		Selection: selection, Inputs: encodeInputs(planned.Inputs),
		// The locks of the whole tree are the parent's: it holds them for its whole
		// run, so the child neither needs nor takes any, and nobody can take them
		// between the parent's steps.
		LockResources: nil,
		// The parent's approval covers the tree, which is why it was pinned.
		ApprovalRequired: false, AutoStart: true,
		State: "queued", RequestedBy: parent.RequestedBy, Via: ViaRunJob, CreatedAt: e.now(),
		StartedByRunID: &parent.ID, Tree: encodeTree(planned.Children),
	}
	return pinnedChild{run: run, steps: withChangedAccounts(built.Steps, foreign), legs: legs, plan: plan.Manifest}, "", nil
}

// settleChildLeg ends a run-job leg because its child ended.
func (e *Engine) settleChildLeg(ctx context.Context, tx pgx.Tx, run store.Run, s ChildSettlement, o *outcome, now time.Time) error {
	if err := store.SettleChildLeg(ctx, tx, s.LegID, s.State, s.Reason, s.Detail, s.Outputs, now); err != nil {
		return ignoreLegMoved(err)
	}
	o.runChanged = true
	level, text := "ok", fmt.Sprintf("The run it started ended %s.", strings.ReplaceAll(s.Outputs["result"], "_", " "))
	if s.State != legSucceeded {
		level, text = "error", s.Reason+"."
	}
	return store.AppendLegLine(ctx, tx, run.ID, s.LegID, level, text, now)
}

// cancelChildOfLeg asks the run a run-job leg started to cancel, in the
// transaction that records why. The child is advanced at once, so a child that
// had not started ends now; one that runs stops its own legs and, if it has
// children, cancels them the same way. Locks are taken parent first, then child,
// which is the only order anything takes them in.
func (e *Engine) cancelChildOfLeg(ctx context.Context, tx pgx.Tx, parent store.Run, legID int64, why string, o *outcome, now time.Time) error {
	child, found, err := store.ChildOfLeg(ctx, tx, legID)
	if err != nil || !found {
		return err
	}
	locked, err := store.LockRun(ctx, tx, child.ID)
	if err != nil {
		return err
	}
	if isFinalRunState(locked.State) {
		return nil
	}
	by := parent.RequestedBy
	if parent.CancelRequestedBy != nil {
		by = *parent.CancelRequestedBy
	}
	if err := store.RequestCancel(ctx, tx, child.ID, by, now); err != nil {
		return err
	}
	if err := store.AppendRunLine(ctx, tx, child.ID, "warn", fmt.Sprintf("Cancel requested because %s (run #%d).", why, parent.ID), now); err != nil {
		return err
	}
	if err := e.record(ctx, tx, nil, "run.cancel", child.ID, map[string]any{"state": locked.State, "because_of_run": parent.ID}); err != nil {
		return err
	}
	o.runChanged = true
	o.extraRuns = append(o.extraRuns, child.ID)
	fresh, err := store.GetRun(ctx, tx, child.ID)
	if err != nil {
		return err
	}
	return e.advanceLocked(ctx, tx, fresh, o)
}
