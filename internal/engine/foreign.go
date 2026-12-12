package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// A run that changes an AWS account other than its environment's (a foreign
// change account A, see spec.ForeignChanges) answers to E(A), the environments
// of A the job may run in: the person needs run in every one of them, approval
// follows their labels and a freeze on any of them holds the run. The set is
// always worked out from what the run pinned (its job snapshot, inventory
// snapshot and selection), never from current files, so it is the same at
// create, approve, start and lock time. A restore only copies config back in
// its own environment and changes no foreign account.

// pinnedDataError means what a run pinned cannot be read or worked out, which
// is final (unlike a database error, which is retried).
type pinnedDataError struct{ err error }

func (e *pinnedDataError) Error() string { return e.err.Error() }
func (e *pinnedDataError) Unwrap() error { return e.err }

// ForeignChangeError is ErrForbidden with the words that name what is missing.
type ForeignChangeError struct{ Message string }

func (e *ForeignChangeError) Error() string { return e.Message }

func (e *ForeignChangeError) Is(target error) bool { return target == ErrForbidden }

// chosenServices lists the selected services in group order, each with the
// version it gets.
func chosenServices(job spec.Job, sel Selection) []spec.ChosenService {
	var chosen []spec.ChosenService
	for _, group := range job.Groups {
		choice, ok := sel[group.ID]
		if !ok {
			continue
		}
		for _, name := range group.Services {
			override, selected := choice.Services[name]
			if !selected {
				continue
			}
			version := choice.Version
			if override != "" {
				version = override
			}
			chosen = append(chosen, spec.ChosenService{Group: group.ID, Service: name, Version: version})
		}
	}
	return chosen
}

// ForeignChangesOf works out the foreign change accounts of a run of the job in
// the environment, for the selected services only.
func ForeignChangesOf(job spec.Job, inv spec.Inventory, envName string, sel Selection) ([]spec.ForeignChange, error) {
	return ForeignChangesOfWithInputs(job, inv, envName, sel, nil)
}

// ForeignChangesOfWithInputs is ForeignChangesOf for a run whose job has inputs.
func ForeignChangesOfWithInputs(job spec.Job, inv spec.Inventory, envName string, sel Selection, inputs map[string]string) ([]spec.ForeignChange, error) {
	environment, ok := inv.Environment(envName)
	if !ok {
		return nil, fmt.Errorf("environment %q is not in the inventory", envName)
	}
	return spec.ForeignChangesWithInputs(job, inv, environment, chosenServices(job, sel), inputs)
}

// RunForeignChanges works out the foreign change accounts of a run from its
// pinned job snapshot, inventory snapshot and selection. For a restore they are
// the accounts of the sites it puts back, which the plan of the run it restores
// names. An error means the pinned data cannot be read: callers must refuse then.
func RunForeignChanges(ctx context.Context, db store.DBTX, run store.Run) ([]spec.ForeignChange, spec.Job, error) {
	var job spec.Job
	if err := json.Unmarshal(run.JobSnapshot, &job); err != nil {
		return nil, job, &pinnedDataError{fmt.Errorf("decode the job snapshot: %w", err)}
	}
	var sel Selection
	if err := json.Unmarshal(run.Selection, &sel); err != nil {
		return nil, job, &pinnedDataError{fmt.Errorf("decode the selection: %w", err)}
	}
	snapshot, err := store.SnapshotByID(ctx, db, run.InventorySnapshotID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, job, &pinnedDataError{err}
	}
	if err != nil {
		return nil, job, err
	}
	var inv spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inv); err != nil {
		return nil, job, &pinnedDataError{fmt.Errorf("decode the inventory snapshot: %w", err)}
	}
	if run.Kind == "restore" {
		changes, err := restoreForeignOf(ctx, db, run, job, inv)
		return changes, job, err
	}
	inputs, err := DecodeInputs(run.Inputs)
	if err != nil {
		return nil, job, &pinnedDataError{err}
	}
	changes, err := ForeignChangesOfWithInputs(job, inv, run.Environment, sel, inputs)
	if err != nil {
		return nil, job, &pinnedDataError{err}
	}
	return changes, job, nil
}

// foreignApprovalRequired reports whether the foreign change accounts of the run
// (worked out from what it pinned) include an environment that needs approval.
// A run whose pinned data cannot be read needs approval too: it must not slip
// past the gate, and the approval step then refuses it with the reason.
func foreignApprovalRequired(ctx context.Context, db store.DBTX, run store.Run) (bool, error) {
	changes, job, err := RunForeignChanges(ctx, db, run)
	if err != nil {
		var unreadable *pinnedDataError
		if errors.As(err, &unreadable) {
			return true, nil
		}
		return false, err
	}
	if len(ForeignApprovalEnvironments(job, changes)) > 0 {
		return true, nil
	}
	return treeApprovalRequired(ctx, db, run)
}

// ApprovalNeeded is whether the run will wait for approval: the flag stored when
// it was created, or a requirement of a foreign change account worked out from
// what it pinned, as the engine decides when it starts (a run whose pinned data
// cannot be read needs approval too).
func ApprovalNeeded(ctx context.Context, db store.DBTX, run store.Run) (bool, error) {
	if run.ApprovalRequired {
		return true, nil
	}
	return foreignApprovalRequired(ctx, db, run)
}

// foreignTarget is the target of the run action in one environment of a
// foreign change account, for the job's folder.
func foreignTarget(env spec.ForeignEnvironment, folderID int64) auth.Target {
	return auth.Target{Label: env.Label, Environment: env.Name, FolderID: folderID}
}

// MissingForeignRun returns the foreign change account and the environments of
// it where p lacks the action (run for a deploy, restore for a restore), none
// when p may act in all of E(A) for every account. An account with an empty E(A) is refused with no environment
// named: the job may not run there at all.
func MissingForeignRun(p auth.Principal, action auth.Action, folderID int64, changes []spec.ForeignChange) (change spec.ForeignChange, missing []string, refused bool) {
	for _, c := range changes {
		if len(c.Environments) == 0 {
			return c, nil, true
		}
		for _, env := range c.Environments {
			if !p.Can(action, foreignTarget(env, folderID)) {
				missing = append(missing, env.Name)
			}
		}
		if len(missing) > 0 {
			return c, missing, true
		}
	}
	return spec.ForeignChange{}, nil, false
}

// foreignRunRefusal words the refusal for MissingForeignRun's result.
func foreignRunRefusal(action auth.Action, c spec.ForeignChange, missing []string) *ForeignChangeError {
	if action == auth.Restore {
		if len(missing) == 0 {
			return &ForeignChangeError{fmt.Sprintf("this restore changes AWS account %s (step %q), but the job may not run in any environment of that account", c.Account, c.Steps[0])}
		}
		return &ForeignChangeError{fmt.Sprintf("this restore changes AWS account %s (step %q), and you may not restore in %s there", c.Account, c.Steps[0], strings.Join(missing, ", "))}
	}
	if len(missing) == 0 {
		return &ForeignChangeError{fmt.Sprintf("this job changes AWS account %s (step %q), but the job may not run in any environment of that account", c.Account, c.Steps[0])}
	}
	return &ForeignChangeError{fmt.Sprintf("this job changes AWS account %s (step %q), and you may not run jobs in %s there", c.Account, c.Steps[0], strings.Join(missing, ", "))}
}

// checkForeignRun refuses p unless it has the action (run, or restore for a
// restore) in all of E(A) of every foreign change account of the run.
func checkForeignRun(p auth.Principal, action auth.Action, folderID int64, changes []spec.ForeignChange) error {
	if c, missing, refused := MissingForeignRun(p, action, folderID, changes); refused {
		return foreignRunRefusal(action, c, missing)
	}
	return nil
}

// ForeignApprovalEnvironments lists, per foreign change account, the
// environments of E(A) whose label the job requires approval for.
func ForeignApprovalEnvironments(job spec.Job, changes []spec.ForeignChange) map[string][]spec.ForeignEnvironment {
	required := map[string][]spec.ForeignEnvironment{}
	for _, c := range changes {
		for _, env := range c.Environments {
			if needsApproval(job, env.Label) {
				required[c.Account] = append(required[c.Account], env)
			}
		}
	}
	return required
}

// ApprovalReason words why a foreign change account makes a run need approval.
func ApprovalReason(account string, environments []spec.ForeignEnvironment) string {
	names := make([]string, len(environments))
	for i, env := range environments {
		names[i] = env.Name
	}
	return fmt.Sprintf("needs approval because it changes account %s (%s)", account, strings.Join(names, ", "))
}

// MayApproveForeign reports whether p has approve for every environment of E(A)
// that requires approval, for the run's folder; when not, it names the first
// such environment that p lacks.
func MayApproveForeign(p auth.Principal, folderID int64, job spec.Job, changes []spec.ForeignChange) (string, bool) {
	required := ForeignApprovalEnvironments(job, changes)
	for _, c := range changes {
		for _, env := range required[c.Account] {
			if !p.Can(auth.Approve, foreignTarget(env, folderID)) {
				return env.Name, false
			}
		}
	}
	return "", true
}

// foreignChecks fills the View fields for the foreign change accounts of a
// queued run: whether its requester may still run in all of E(A), and whether
// a freeze applies to any environment of it. The run's own checks come first.
// It hands back the foreign changes and the tree jobs it read, for the window check.
func (e *Engine) foreignChecks(ctx context.Context, tx store.DBTX, view *View, requester auth.Principal, active []store.Freeze) ([]spec.ForeignChange, []TreeJob, error) {
	run := view.Run
	changes, _, err := RunForeignChanges(ctx, tx, run)
	if err != nil {
		var unreadable *pinnedDataError
		if errors.As(err, &unreadable) {
			view.RequesterProblem = "could not work out which AWS accounts the run changes: " + err.Error()
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if c, missing, refused := MissingForeignRun(requester, runAction(run), run.FolderID, changes); refused {
		reason := foreignRunRefusal(runAction(run), c, missing).Message
		view.RequesterProblem = reasonRequesterLostPermission + ": " + reason
		return nil, nil, nil
	}
	jobs, err := TreeJobs(ctx, tx, run)
	if err != nil {
		var unreadable *pinnedDataError
		if errors.As(err, &unreadable) {
			view.RequesterProblem = "could not work out which AWS accounts the jobs the run starts change: " + err.Error()
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if err := treeForeignRun(jobs, requester, runAction(run)); err != nil {
		view.RequesterProblem = reasonRequesterLostPermission + ": " + err.Error()
		return nil, nil, nil
	}
	if view.Frozen != "" {
		return changes, jobs, nil
	}
	if view.Frozen, _ = foreignFreeze(run, changes, active); view.Frozen == "" {
		view.Frozen, _ = treeForeignFreeze(run, jobs, active)
	}
	return changes, jobs, nil
}

// foreignFreeze returns the reason, and the account, of the first freeze that
// applies to an environment of E(A) of a foreign change account; "" when none.
func foreignFreeze(run store.Run, changes []spec.ForeignChange, active []store.Freeze) (reason, account string) {
	for _, c := range changes {
		for _, env := range c.Environments {
			frozenRun := run
			frozenRun.Environment = env.Name
			if why := store.FrozenReason(frozenRun, active); why != "" {
				return fmt.Sprintf("%s (environment %s, account %s)", why, env.Name, c.Account), c.Account
			}
		}
	}
	return "", ""
}

// checkForeignBeforeWriting is for an action that queues a leg which may write
// again (check again): the person needs run in every environment of E(A) of
// each foreign change account, as a starter does, and no freeze may apply.
func (e *Engine) checkForeignBeforeWriting(ctx context.Context, tx store.DBTX, p auth.Principal, run store.Run) error {
	changes, _, err := RunForeignChanges(ctx, tx, run)
	if err != nil {
		var unreadable *pinnedDataError
		if errors.As(err, &unreadable) {
			return &ForeignChangeError{Message: "could not work out which AWS accounts the run changes: " + err.Error()}
		}
		return err
	}
	if err := checkForeignRun(p, runAction(run), run.FolderID, changes); err != nil {
		return err
	}
	jobs, err := TreeJobs(ctx, tx, run)
	if err != nil {
		var unreadable *pinnedDataError
		if errors.As(err, &unreadable) {
			return &ForeignChangeError{Message: "could not work out which AWS accounts the jobs the run starts change: " + err.Error()}
		}
		return err
	}
	if err := treeForeignRun(jobs, p, runAction(run)); err != nil {
		return err
	}
	if len(changes) == 0 && len(jobs) == 0 {
		return nil
	}
	active, err := store.ActiveFreezes(ctx, tx, e.now())
	if err != nil {
		return err
	}
	reason, account := foreignFreeze(run, changes, active)
	if reason == "" {
		reason, account = treeForeignFreeze(run, jobs, active)
	}
	if reason != "" {
		return &ForeignChangeError{Message: fmt.Sprintf("this run changes AWS account %s, and a freeze holds it: %s", account, reason)}
	}
	return nil
}

// withChangedAccounts records on each step the foreign change accounts that
// name it, so the scheduler counts a leg of the step against those accounts too.
// The changes come from what the run pinned, as ForeignChangesOfWithInputs and
// RestoreForeignChanges work them out; the step names are those of the plan.
func withChangedAccounts(steps []store.RunStep, changes []spec.ForeignChange) []store.RunStep {
	if len(changes) == 0 {
		return steps
	}
	byStep := map[string][]string{}
	for _, change := range changes {
		for _, name := range change.Steps {
			byStep[name] = append(byStep[name], change.Account)
		}
	}
	for i := range steps {
		steps[i].ChangedAccounts = byStep[steps[i].Name]
	}
	return steps
}
