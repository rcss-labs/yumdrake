package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	reasonRequesterLostPermission = "the person who started the run no longer has permission to run it"
	reasonRequesterDisabled       = "the person who started the run is disabled"
)

// checkQueuedRun fills the View fields Decide needs before a queued run may
// take locks: whether its requester may still run it, and whether a freeze
// applies. It runs inside the advance transaction.
func (e *Engine) checkQueuedRun(ctx context.Context, tx pgx.Tx, view *View) error {
	run := view.Run
	requester, err := auth.Resolve(ctx, tx, run.RequestedBy, "")
	switch {
	case errors.Is(err, auth.ErrDisabled):
		view.RequesterProblem = reasonRequesterDisabled
		return nil
	case errors.Is(err, store.ErrNotFound):
		view.RequesterProblem = reasonRequesterLostPermission
		return nil
	case err != nil:
		return fmt.Errorf("re-check the requester of run %d: %w", run.ID, err)
	}
	action := auth.Run
	if run.Kind == "restore" {
		action = auth.Restore
	}
	if !requester.Can(action, targetOf(run)) {
		view.RequesterProblem = reasonRequesterLostPermission
		return nil
	}
	if run.StartedByRunID != nil {
		// The run its parent started: the tree passed freeze and quota when the
		// parent was created and the parent holds the locks. Only the requester
		// is looked at again.
		return nil
	}
	if action == auth.Run {
		if err := checkTreeAuthority(requester, auth.Run, run); err != nil {
			view.RequesterProblem = reasonRequesterLostPermission + ": " + err.Error()
			return nil
		}
	}
	if run.Kind != "restore" { // a restore is never held back by requires
		if err := e.checkQueuedRequires(ctx, tx, view); err != nil {
			return err
		}
		if view.RequiresProblem != "" {
			return nil
		}
	}
	active, err := store.ActiveFreezes(ctx, tx, e.now())
	if err != nil {
		return err
	}
	view.Frozen = store.FrozenReason(run, active)
	if view.Frozen == "" {
		// A freeze that begins before the run has started covers the jobs it
		// starts too, as it would cover a run of each; once running, nothing is
		// looked at again.
		view.Frozen = treeFreeze(run, active)
	}
	changes, jobs, err := e.foreignChecks(ctx, tx, view, requester, active)
	if err != nil {
		return err
	}
	// A freeze wins over a window, and a run that fails or waits for something else is not looked at.
	if view.Frozen != "" || view.RequesterProblem != "" || run.Kind == "restore" {
		return nil
	}
	return e.windowCheck(ctx, tx, view, changes, jobs)
}

// checkQueuedRequires checks the requires entries of the run's pinned job, and
// of the jobs its run-job steps start, against the legs the run was planned
// with, as they stand now. It reads the pinned job (run.JobSnapshot), never the
// current file: removing requires from the YAML does not release a queued run
// and adding it does not catch one. When the entries are met it pins the runs
// that satisfy them (rewriting requires_met); when not, it fills
// view.RequiresProblem. It runs in the advance transaction that would move the
// run to running, so a restore that is open, or a newer failed attempt that is
// final, when it reads always blocks.
func (e *Engine) checkQueuedRequires(ctx context.Context, tx pgx.Tx, view *View) error {
	run := view.Run
	var job spec.Job
	if err := json.Unmarshal(run.JobSnapshot, &job); err != nil {
		view.RequiresProblem = "No longer allowed by requires: could not read the job the run was planned with: " + err.Error()
		return nil
	}
	members, err := treeMembers(run)
	if err != nil {
		return nil //nolint:nilerr // an unreadable tree is reported by the checks that need it
	}
	if len(job.Requires) == 0 && len(members) == 0 {
		return nil
	}
	snapshot, ok, err := store.ActiveSnapshot(ctx, tx)
	if err != nil {
		return err
	}
	if !ok { // the inventory the run was planned with still says what its labels were
		if snapshot, err = store.SnapshotByID(ctx, tx, run.InventorySnapshotID); err != nil {
			return fmt.Errorf("read the inventory for the requires check of run %d: %w", run.ID, err)
		}
	}
	var inventory spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
		return fmt.Errorf("decode the inventory for the requires check of run %d: %w", run.ID, err)
	}
	now := e.now()
	met, refusal, err := e.checkRequires(ctx, tx, job, run.Label, inventory, storedTargets(view.Steps, view.Legs), now)
	if err != nil {
		return err
	}
	var unmet []RequiresUnmet
	if refusal != nil {
		unmet = refusal.Unmet
	}
	childUnmet, err := e.checkTreeRequires(ctx, tx, run, inventory, now)
	if err != nil {
		return err
	}
	unmet = append(unmet, childUnmet...)
	if len(unmet) > 0 {
		view.RequiresProblem = requiresReason(&RequiresError{Unmet: unmet})
		return nil
	}
	return e.pinRequiresMet(ctx, tx, run, met)
}

// checkTreeRequires repeats, for each job of the run's tree, the check made when
// the tree was planned: the child's pinned entries against the services and
// versions it was planned with.
func (e *Engine) checkTreeRequires(ctx context.Context, tx pgx.Tx, run store.Run, today spec.Inventory, now time.Time) ([]RequiresUnmet, error) {
	jobs, err := TreeJobs(ctx, tx, run)
	if err != nil {
		var unreadable *pinnedDataError
		if errors.As(err, &unreadable) {
			return nil, nil // the foreign checks say so
		}
		return nil, err
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	pinned, err := store.SnapshotByID(ctx, tx, run.InventorySnapshotID)
	if err != nil {
		return nil, fmt.Errorf("read the inventory snapshot of run %d: %w", run.ID, err)
	}
	var planned spec.Inventory
	if err := json.Unmarshal(pinned.Inventory, &planned); err != nil {
		return nil, fmt.Errorf("decode the inventory snapshot of run %d: %w", run.ID, err)
	}
	var unmet []RequiresUnmet
	for _, member := range jobs {
		if len(member.Job.Requires) == 0 {
			continue
		}
		built, problems := BuildWithInputs(member.Job, planned, run.Environment, member.Selection, member.Inputs)
		if len(problems) > 0 {
			// Without its legs the rule cannot be judged, and a rule that cannot be judged is not met.
			unmet = append(unmet, RequiresUnmet{Header: fmt.Sprintf("job %s (step %s): could not check the rule, the job can no longer be planned as it was pinned: %s",
				member.PlannedChild.Job, member.Step, problems.Error())})
			continue
		}
		_, refusal, err := e.checkRequires(ctx, tx, member.Job, run.Label, today, builtTargets(built), now)
		if err != nil {
			return nil, err
		}
		if refusal != nil {
			unmet = append(unmet, prefixRequires(refusal, fmt.Sprintf("job %s (step %s): ", member.PlannedChild.Job, member.Step)).Unmet...)
		}
	}
	return unmet, nil
}

// pinRequiresMet rewrites runs.requires_met when the runs that satisfy the
// entries are not the ones pinned at creation.
func (e *Engine) pinRequiresMet(ctx context.Context, tx pgx.Tx, run store.Run, met []store.RequiresMet) error {
	var pinned []store.RequiresMet
	if len(run.RequiresMet) > 0 {
		if err := json.Unmarshal(run.RequiresMet, &pinned); err != nil {
			pinned = nil // unreadable: write it afresh
		}
	}
	same := slices.EqualFunc(pinned, met, func(a, b store.RequiresMet) bool {
		return a.Entry == b.Entry && a.Job == b.Job && a.Service == b.Service && a.Version == b.Version &&
			a.RunID == b.RunID && a.Environment == b.Environment && a.FinishedAt.Equal(b.FinishedAt)
	})
	if same {
		return nil
	}
	return store.SetRunRequiresMet(ctx, tx, run.ID, encodeRequiresMet(met))
}

// recordRequiresEnd audits a run ended because the runs its requires entries
// need no longer qualify. No principal: the system ended it.
func (e *Engine) recordRequiresEnd(ctx context.Context, tx pgx.Tx, run store.Run, reason string) error {
	return audit.Record(ctx, tx, nil, e.now(), audit.Event{
		Action: "run.fail_requires", TargetType: "run", TargetID: fmt.Sprint(run.ID),
		Detail: map[string]any{"reason": reason},
	})
}

// attachFreezes gives each resolve leg the freezes in force, so the runner shows
// them as a preflight check without reading the freezes table. The check that
// moves a run from queued to running still reads them itself.
func (e *Engine) attachFreezes(ctx context.Context, tx pgx.Tx, legs []store.Leg, now time.Time) error {
	active, err := store.ActiveFreezes(ctx, tx, now)
	if err != nil {
		return err
	}
	input := store.FreezesInput(active)
	for i := range legs {
		if legs[i].Kind == "resolve" {
			legs[i].Input = input
		}
	}
	return nil
}

// recordUnauthorizedEnd audits a run ended because its requester may no longer
// run it. No principal: the system ended it.
func (e *Engine) recordUnauthorizedEnd(ctx context.Context, tx pgx.Tx, run store.Run, reason string) error {
	return audit.Record(ctx, tx, nil, e.now(), audit.Event{
		Action: "run.fail_unauthorized", TargetType: "run", TargetID: fmt.Sprint(run.ID),
		Detail: map[string]any{"requested_by": run.RequestedBy, "reason": reason},
	})
}

// treeFreeze is the reason of the first freeze that covers a job the run's
// run-job steps start, "" when none does.
func treeFreeze(run store.Run, active []store.Freeze) string {
	members, err := treeMembers(run)
	if err != nil {
		return ""
	}
	for _, member := range members {
		covered := run
		covered.JobID, covered.JobSourceID, covered.FolderID = member.Job, member.JobSourceID, member.FolderID
		if reason := store.FrozenReason(covered, active); reason != "" {
			return fmt.Sprintf("%s (job %s, started by step %s)", reason, member.Job, member.Step)
		}
	}
	return ""
}
