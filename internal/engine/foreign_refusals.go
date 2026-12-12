package engine

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// ForeignRefusals says, for one person and one run, what the cross-account
// rule (checkForeignRun) answers for each action the run page offers: the
// refusal the action would meet, "" when the rule lets the person take it or
// the action is not offered in the run's state. The web app hides a refused
// action and shows the reason, instead of offering it and getting a 403.
type ForeignRefusals struct {
	// Start is for starting a planned run (restore for a restore run, run otherwise),
	// worked out from what the run pinned, as Start does.
	Start string
	// Rerun is for re-running the failed services of a finished deploy run.
	Rerun string
	// RunAgain is for planning the run's selection again (invalidated, rejected, expired).
	RunAgain string
	// Restore is for restoring every service the run changed.
	Restore string
}

// ForeignRefusalsFor works out ForeignRefusals for p and run with the same
// checks the actions apply. It writes nothing. Data that cannot be read leaves
// the field "": the action itself then answers with the reason.
func (e *Engine) ForeignRefusalsFor(ctx context.Context, p auth.Principal, run store.Run) ForeignRefusals {
	var refusals ForeignRefusals
	switch run.State {
	case "planned":
		refusals.Start = e.startForeignRefusal(ctx, p, run)
	case "succeeded", "partially_succeeded", "failed", "cancelled":
		refusals.Restore = e.RestoreForeignRefusal(ctx, p, run, nil)
	}
	if run.Kind != "deploy" {
		return refusals
	}
	switch run.State {
	case "partially_succeeded", "failed", "cancelled":
		given, inputsErr := DecodeInputs(run.Inputs)
		if _, _, sel, err := e.RerunSelection(ctx, p, run.ID); err == nil && inputsErr == nil {
			refusals.Rerun = e.currentJobForeignRefusal(ctx, p, run, sel, given)
		}
	case "invalidated", "rejected", "expired":
		var sel Selection
		if err := json.Unmarshal(run.Selection, &sel); err == nil {
			refusals.RunAgain = e.currentJobForeignRefusal(ctx, p, run, sel, nil)
		}
	}
	return refusals
}

// startForeignRefusal is the refusal Start gives for the foreign accounts the
// run pinned and the jobs it starts; "" when Start would not refuse for them.
func (e *Engine) startForeignRefusal(ctx context.Context, p auth.Principal, run store.Run) string {
	needed := runAction(run)
	if !p.Can(needed, targetOf(run)) {
		return "" // Start refuses without naming an account
	}
	foreign, _, err := RunForeignChanges(ctx, e.db, run)
	if err != nil {
		var unreadable *pinnedDataError
		if errors.As(err, &unreadable) {
			return "could not work out which AWS accounts the run changes: " + err.Error()
		}
		return ""
	}
	if c, missing, refused := MissingForeignRun(p, needed, run.FolderID, foreign); refused {
		return foreignRunRefusal(needed, c, missing).Message
	}
	if checkTreeAuthority(p, needed, run) != nil {
		return ""
	}
	treeJobs, err := TreeJobs(ctx, e.db, run)
	if err != nil {
		var unreadable *pinnedDataError
		if errors.As(err, &unreadable) {
			return "could not work out which AWS accounts the jobs the run starts change: " + err.Error()
		}
		return ""
	}
	var refusal *ForeignChangeError
	if errors.As(treeForeignRun(treeJobs, p, needed), &refusal) {
		return refusal.Message
	}
	return ""
}

// currentJobForeignRefusal is the refusal a new run of the run's job (its last
// good version, against the active inventory) with sel and the given inputs
// would meet, as prepareRun checks it; "" when none, when the action answers
// with a plain 403 (unknown environment, no run on its target), or when the
// job cannot be run at all. given is nil when the person sends no answers.
func (e *Engine) currentJobForeignRefusal(ctx context.Context, p auth.Principal, run store.Run, sel Selection, given map[string]string) string {
	source, err := store.GetJobSource(ctx, e.db, run.JobSourceID)
	if err != nil || !source.Runnable || len(source.LastGood) == 0 {
		return ""
	}
	snapshot, ok, err := store.ActiveSnapshot(ctx, e.db)
	if err != nil || !ok {
		return ""
	}
	var job spec.Job
	var inventory spec.Inventory
	if json.Unmarshal(source.LastGood, &job) != nil || json.Unmarshal(snapshot.Inventory, &inventory) != nil {
		return ""
	}
	environment, known := inventory.Environment(run.Environment)
	if !known || !p.Can(auth.Run, auth.Target{Label: environment.Label, Environment: run.Environment, FolderID: source.FolderID}) {
		return ""
	}
	inputs, problems := job.CheckInputs(given)
	if len(problems) > 0 {
		return ""
	}
	foreign, err := ForeignChangesOfWithInputs(job, inventory, run.Environment, sel, inputs)
	if err != nil {
		return ""
	}
	if c, missing, refused := MissingForeignRun(p, auth.Run, source.FolderID, foreign); refused {
		return foreignRunRefusal(auth.Run, c, missing).Message
	}
	return ""
}

// RestoreForeignRefusal is the cross-account refusal a restore of the named
// services of run would meet for p ("" when none); no services means every
// service the run changed.
func (e *Engine) RestoreForeignRefusal(ctx context.Context, p auth.Principal, run store.Run, services []string) string {
	_, err := e.planRestore(ctx, e.db, p, run.ID, services, "web", false)
	var refusal *ForeignChangeError
	if errors.As(err, &refusal) {
		return refusal.Message
	}
	return ""
}
