package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// People's actions on runs. Each checks permission, changes state and writes
// its audit entry in one transaction.

// Create plans a new run: it checks the person may run the job against the
// target, builds the legs and locks from the selection, and stores the run in
// resolving with a snapshot of the job. The resolve leg is queued; the run
// becomes planned (or, with autoStart, moves on) when it succeeds.
func (e *Engine) Create(ctx context.Context, p auth.Principal, jobSourceID int64, envName string, sel Selection, via string, autoStart bool) (store.Run, error) {
	return e.create(ctx, p, jobSourceID, envName, sel, nil, via, autoStart, nil)
}

// CreateWithInputs is Create for a job that asks questions: inputs are the
// answers by input name, as text. They are checked against the job's inputs
// (an *InputsError names every problem), completed with the defaults and kept
// with the run. A job without inputs takes none.
func (e *Engine) CreateWithInputs(ctx context.Context, p auth.Principal, jobSourceID int64, envName string, sel Selection, inputs map[string]string, via string, autoStart bool) (store.Run, error) {
	return e.create(ctx, p, jobSourceID, envName, sel, inputs, via, autoStart, nil)
}

// create is Create for a run that may follow another (a re-run of failed
// services): a non-nil parentRunID is stored on the run and named in its audit entry.
func (e *Engine) create(ctx context.Context, p auth.Principal, jobSourceID int64, envName string, sel Selection, inputs map[string]string, via string, autoStart bool, parentRunID *int64) (store.Run, error) {
	prepared, err := e.prepare(ctx, e.db, p, jobSourceID, envName, sel, inputs)
	if err != nil {
		return store.Run{}, err
	}
	var created store.Run
	err = e.inTx(ctx, 0, func(tx pgx.Tx, o *outcome) error {
		created, err = e.createIn(ctx, tx, prepared, p, via, autoStart, parentRunID, nil, nil, "")
		return err
	})
	if err != nil {
		return store.Run{}, err
	}
	e.publish(ctx, created.ID, outcome{runChanged: true, legsQueued: true})
	return created, nil
}

// prepared is a run that has passed every check that needs no lock: the job
// and inventory it was planned against, the plan itself and what the person may
// do. createIn stores it.
type prepared struct {
	source        store.JobSource
	snapshot      store.Snapshot
	job           spec.Job
	inventory     spec.Inventory
	environment   spec.Environment
	envName       string
	selection     Selection
	built         Built
	foreign       []spec.ForeignChange
	selectionJSON []byte
	// inputs are the final values of the job's inputs (nil when it has none).
	inputs map[string]string
	// tree is the jobs the run's run-job steps start, planned with the run;
	// treeApproval says some job in it needs approval here.
	tree         []PlannedChild
	treeApproval bool
	// requiresMet is the JSON list of the runs that satisfied the job's requires
	// entries ("[]" for none), pinned in runs.requires_met.
	requiresMet []byte
}

// needsApproval says whether the run needs approval: by its own label or
// because it changes a foreign account whose environments need approval.
func (pr prepared) needsApproval() bool {
	return needsApproval(pr.job, pr.environment.Label) || len(ForeignApprovalEnvironments(pr.job, pr.foreign)) > 0 || pr.treeApproval
}

// prepare reads the job and the active inventory with db (a pool or a
// transaction), checks the person may run the job against the target, builds
// the legs and locks from the selection and checks the accounts are connected.
// It writes nothing.
func (e *Engine) prepare(ctx context.Context, db store.DBTX, p auth.Principal, jobSourceID int64, envName string, sel Selection, given map[string]string) (prepared, error) {
	return e.prepareRun(ctx, db, p, jobSourceID, envName, sel, given, true, nil)
}

// prepareRun is prepare with the requires check switched on or off: saving a
// schedule is not checked against requires (the answer changes by the hour); each
// firing is. skipRequires names the run-job steps whose children are not
// checked (a re-run leaves out the ones that already succeeded).
func (e *Engine) prepareRun(ctx context.Context, db store.DBTX, p auth.Principal, jobSourceID int64, envName string, sel Selection, given map[string]string, requires bool, skipRequires map[string]bool) (prepared, error) {
	source, err := store.GetJobSource(ctx, db, jobSourceID)
	if err != nil {
		return prepared{}, fmt.Errorf("create run: %w", err)
	}
	if !source.Runnable || len(source.LastGood) == 0 {
		return prepared{}, fmt.Errorf("create run: %w: the job has problems or was never read", ErrNotRunnable)
	}
	snapshot, ok, err := store.ActiveSnapshot(ctx, db)
	if err != nil {
		return prepared{}, fmt.Errorf("create run: %w", err)
	}
	if !ok {
		return prepared{}, fmt.Errorf("create run: %w: no inventory is active", ErrNotRunnable)
	}
	var job spec.Job
	if err := json.Unmarshal(source.LastGood, &job); err != nil {
		return prepared{}, fmt.Errorf("create run: decode job: %w", err)
	}
	var inventory spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
		return prepared{}, fmt.Errorf("create run: decode inventory: %w", err)
	}

	environment, known := inventory.Environment(envName)
	if known && !p.Can(auth.Run, auth.Target{Label: environment.Label, Environment: envName, FolderID: source.FolderID}) {
		return prepared{}, fmt.Errorf("create run: %w", ErrForbidden)
	}
	inputs, inputProblems := job.CheckInputs(given)
	if len(inputProblems) > 0 {
		return prepared{}, inputsProblems(job, inputProblems)
	}
	if problems := reservedTextProblems(job, sel, given); len(problems) > 0 {
		return prepared{}, &SelectionError{Problems: problems}
	}
	built, problems := BuildWithInputs(job, inventory, envName, sel, inputs)
	if len(problems) > 0 { // includes an unknown environment, which has no label to check
		return prepared{}, &SelectionError{Problems: problems}
	}
	foreign, err := ForeignChangesOfWithInputs(job, inventory, envName, sel, inputs)
	if err != nil {
		return prepared{}, fmt.Errorf("create run: %w: %w", ErrNotRunnable, err)
	}
	if err := checkForeignRun(p, auth.Run, source.FolderID, foreign); err != nil {
		return prepared{}, fmt.Errorf("create run: %w", err)
	}
	// The requires entries come after the legs with their versions exist and the
	// person's rights are known, before the tree is planned and before the open-run
	// quota (createIn): a refusal needs no row lock.
	var requiresMet []store.RequiresMet
	if requires {
		var refusal *RequiresError
		requiresMet, refusal, err = e.checkRequires(ctx, db, job, environment.Label, inventory, builtTargets(built), e.now())
		if err != nil {
			return prepared{}, fmt.Errorf("create run: %w", err)
		}
		if refusal != nil {
			return prepared{}, refusal
		}
	}
	// The jobs this one starts are planned now, with the same checks as a run of
	// each: the approval covers the tree because the tree is pinned here.
	tree, err := e.planTree(ctx, db, p, job, nil, inventory, environment, sel, inputs, requires, skipRequires)
	if err != nil {
		return prepared{}, err
	}
	if problems := orderingProblems(job, built, tree.children); len(problems) > 0 {
		return prepared{}, &SelectionError{Problems: problems}
	}
	if len(tree.resources) > 0 {
		built.Resources = mergeResources(built.Resources, tree.resources)
		for account, why := range tree.accounts {
			if built.Accounts[account] == "" {
				built.Accounts[account] = why
			}
		}
	}
	if err := checkSlackConnected(ctx, db, job, built); err != nil {
		return prepared{}, err
	}
	if err := checkWebhookSecret(ctx, db, job); err != nil {
		return prepared{}, err
	}
	if err := checkCoralogixSecret(ctx, db, job); err != nil {
		return prepared{}, err
	}
	if err := e.checkAccountsConnected(ctx, db, environment, built.Legs, inventory, built.Accounts); err != nil {
		return prepared{}, err
	}
	selectionJSON, err := json.Marshal(sel)
	if err != nil {
		return prepared{}, fmt.Errorf("create run: encode selection: %w", err)
	}
	return prepared{source: source, snapshot: snapshot, job: job, inventory: inventory, environment: environment,
		envName: envName, selection: sel, built: built, foreign: foreign, selectionJSON: selectionJSON, inputs: inputs,
		tree: tree.children, treeApproval: tree.approval, requiresMet: encodeRequiresMet(requiresMet)}, nil
}

// createIn stores a prepared run in the caller's transaction: it enforces the
// open-run caps, attaches the freezes, inserts the run and its first line and
// audits it as run.create. A non-nil scheduleID or triggerID marks the run as started by
// that schedule or trigger (named originName in the audit entry). The caller publishes
// the wake-ups (outcome{runChanged, legsQueued}) once its transaction commits.
func (e *Engine) createIn(ctx context.Context, tx pgx.Tx, pr prepared, p auth.Principal, via string, autoStart bool, parentRunID, scheduleID, triggerID *int64, originName string) (store.Run, error) {
	now := e.now()
	legs := pr.built.Legs
	for i := range legs {
		if legs[i].State == legQueued {
			queuedAt := now
			legs[i].QueuedAt = &queuedAt
		}
	}
	skipped, err := json.Marshal(pr.built.Skipped) // nil encodes as null: the store keeps [] for none
	if err != nil {
		return store.Run{}, fmt.Errorf("create run: encode skipped steps: %w", err)
	}
	if pr.built.Skipped == nil {
		skipped = []byte("[]")
	}
	run := store.Run{
		Kind: "deploy", SkippedSteps: skipped, JobSourceID: pr.source.ID, JobID: pr.job.ID, JobSnapshot: pr.source.LastGood,
		InventoryCommit: pr.snapshot.Commit, JobCommit: pr.source.LastGoodCommit, InventorySnapshotID: pr.snapshot.ID,
		Environment: pr.envName, Label: pr.environment.Label, AWSAccount: pr.environment.AWSAccount, FolderID: pr.source.FolderID,
		Selection: pr.selectionJSON, Inputs: encodeInputs(pr.inputs), LockResources: pr.built.Resources, Tree: encodeTree(pr.tree),
		ApprovalRequired: pr.needsApproval(), AutoStart: autoStart, RequiresMet: pr.requiresMet,
		State: "resolving", RequestedBy: p.UserID, Via: via, CreatedAt: now, ParentRunID: parentRunID, ScheduleID: scheduleID, TriggerID: triggerID,
	}
	if err := e.checkOpenRunCaps(ctx, tx, p.UserID, pr.envName); err != nil {
		return store.Run{}, fmt.Errorf("create run: %w", err)
	}
	if err := e.attachFreezes(ctx, tx, legs, now); err != nil {
		return store.Run{}, fmt.Errorf("create run: %w", err)
	}
	created, err := store.InsertRun(ctx, tx, run, withChangedAccounts(pr.built.Steps, pr.foreign), legs)
	if err != nil {
		return store.Run{}, fmt.Errorf("create run: %w", err)
	}
	line := fmt.Sprintf("Run created by %s for %s in %s; working out the plan.", displayName(p), pr.job.ID, pr.envName)
	if scheduleID != nil {
		line = fmt.Sprintf("Run started by the schedule %s, owned by %s, for %s in %s; working out the plan.", originName, displayName(p), pr.job.ID, pr.envName)
	}
	if triggerID != nil {
		line = fmt.Sprintf("Run started by the trigger %s, owned by %s, for %s in %s; working out the plan.", originName, displayName(p), pr.job.ID, pr.envName)
	}
	if err := store.AppendRunLine(ctx, tx, created.ID, "info", line, now); err != nil {
		return store.Run{}, err
	}
	var met []store.RequiresMet
	if len(pr.requiresMet) > 0 {
		if err := json.Unmarshal(pr.requiresMet, &met); err != nil {
			return store.Run{}, fmt.Errorf("create run: decode requires_met: %w", err)
		}
	}
	if allowed := allowedByRequiresLine(met); allowed != "" {
		if err := store.AppendRunLine(ctx, tx, created.ID, "info", allowed, now); err != nil {
			return store.Run{}, err
		}
	}
	detail := map[string]any{"job_id": pr.job.ID, "environment": pr.envName, "via": via, "auto_start": autoStart, "approval_required": created.ApprovalRequired}
	if len(pr.inputs) > 0 {
		detail["inputs"] = pr.inputs
	}
	if len(met) > 0 {
		detail["requires_met"] = requiresMetRunIDs(met)
	}
	if parentRunID != nil {
		detail["rerun_of"] = *parentRunID
	}
	if scheduleID != nil {
		detail["schedule"] = originName
		detail["schedule_id"] = *scheduleID
	}
	if triggerID != nil {
		detail["trigger"] = originName
		detail["trigger_id"] = *triggerID
	}
	if err := audit.Record(ctx, tx, &p, now, audit.Event{
		Action: "run.create", TargetType: "run", TargetID: fmt.Sprint(created.ID), Detail: withCardDetail(ctx, detail),
	}); err != nil {
		return store.Run{}, err
	}
	return created, nil
}

// checkOpenRunCaps refuses, with a *TooManyRunsError, a new run for a person
// who already has their share of open runs (resolving, planned, waiting for
// approval or queued) or for an environment that has its share. A resolve leg
// is queued the moment a run exists and every runner claims from one queue, so
// without a cap one person with the run permission could put any number of
// legs ahead of everyone else's. It counts and locks inside the transaction
// that inserts the run (see store.LockAndCountOpenRuns). Administrators are
// not exempt: nothing else in the engine exempts them from limits, and an
// admin's loop floods the queue like anyone's.
func (e *Engine) checkOpenRunCaps(ctx context.Context, tx pgx.Tx, userID int64, environment string) error {
	byUser, byEnvironment, err := store.LockAndCountOpenRuns(ctx, tx, userID, environment)
	if err != nil {
		return err
	}
	if byUser >= e.quotas.PerUser {
		return &TooManyRunsError{Open: byUser, Limit: e.quotas.PerUser}
	}
	if byEnvironment >= e.quotas.PerEnvironment {
		return &TooManyRunsError{Environment: environment, Open: byEnvironment, Limit: e.quotas.PerEnvironment}
	}
	return nil
}

// checkAccountsConnected refuses, with ErrNotRunnable, a run whose
// environment account, or the account of a selected service's ECR repository,
// is not connected: its legs could never get credentials.
func (e *Engine) checkAccountsConnected(ctx context.Context, db store.DBTX, environment spec.Environment, legs []store.Leg, inventory spec.Inventory, others map[string]string) error {
	needed := map[string]string{environment.AWSAccount: "the environment's account"}
	for account, why := range others {
		if _, seen := needed[account]; !seen {
			needed[account] = why
		}
	}
	for _, leg := range legs {
		if leg.Kind != "step" || leg.Version == "" { // a version-less leg never reads ECR
			continue
		}
		uri := inventory.Services[leg.Service].Environments[environment.Name].ECRRepository
		if uri == "" {
			continue
		}
		repo, err := awsx.ParseECRRepository(uri, e.aws)
		if err != nil {
			return fmt.Errorf("create run: %w: service %s: %w", ErrNotRunnable, leg.Service, err)
		}
		if _, seen := needed[repo.Account]; !seen {
			needed[repo.Account] = "the ECR repository of " + leg.Service
		}
	}
	accounts := make([]string, 0, len(needed))
	for account := range needed {
		accounts = append(accounts, account)
	}
	sort.Strings(accounts)
	var missing []string
	for _, account := range accounts {
		_, err := store.AWSAccountByAccountID(ctx, db, account)
		if errors.Is(err, store.ErrNotFound) {
			missing = append(missing, fmt.Sprintf("%s (%s)", account, needed[account]))
		} else if err != nil {
			return fmt.Errorf("create run: check AWS accounts: %w", err)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("create run: %w: AWS account not connected: %s; connect it under AWS accounts first", ErrNotRunnable, strings.Join(missing, ", "))
	}
	return nil
}

func needsApproval(job spec.Job, label string) bool {
	if job.Approval == nil {
		return false
	}
	for _, l := range job.Approval.Labels {
		if l == label {
			return true
		}
	}
	return false
}

// lockedRunFor locks the run and checks the person may do action to it.
func (e *Engine) lockedRunFor(ctx context.Context, tx pgx.Tx, p auth.Principal, runID int64, action auth.Action) (store.Run, error) {
	run, err := store.LockRun(ctx, tx, runID)
	if err != nil {
		return store.Run{}, err
	}
	if !p.Can(action, targetOf(run)) {
		return store.Run{}, ErrForbidden
	}
	return run, nil
}

// moveTo changes a locked run's state for an action, writing the run-level line.
// For a final state the reason is kept on the run as its end reason and said in the line.
func (e *Engine) moveTo(ctx context.Context, tx pgx.Tx, run store.Run, state, reason, actor string, o *outcome) error {
	now := e.now()
	if err := store.UpdateRunState(ctx, tx, run.ID, state, "", now); err != nil {
		return err
	}
	if state != run.State {
		if err := e.onEnterState(ctx, tx, run, state, now); err != nil {
			return err
		}
	}
	if isFinalRunState(state) && reason != "" {
		if err := store.SetEndReason(ctx, tx, run.ID, reason); err != nil {
			return err
		}
	}
	level, text := transitionLine(run.State, state, reason)
	if actor != "" {
		text = actor + ": " + text
	}
	if err := store.AppendRunLine(ctx, tx, run.ID, level, text, now); err != nil {
		return err
	}
	if isFinalRunState(state) {
		if err := store.ReleaseLocks(ctx, tx, run.ID); err != nil {
			return err
		}
		o.finished = true
		if run.StartedByRunID != nil {
			o.extraRuns = append(o.extraRuns, *run.StartedByRunID)
		}
	}
	o.runChanged = true
	return nil
}

func (e *Engine) record(ctx context.Context, tx pgx.Tx, p *auth.Principal, action string, runID int64, detail map[string]any) error {
	return audit.Record(ctx, tx, p, e.now(), audit.Event{Action: action, TargetType: "run", TargetID: fmt.Sprint(runID), Detail: detail})
}

// Start lets a person start a planned run: it waits for approval if the job
// needs one, otherwise it queues and tries to take its locks at once.
func (e *Engine) Start(ctx context.Context, p auth.Principal, runID int64) error {
	return e.inTx(ctx, runID, func(tx pgx.Tx, o *outcome) error {
		run, err := store.LockRun(ctx, tx, runID)
		if err != nil {
			return fmt.Errorf("start run %d: %w", runID, err)
		}
		// A restore goes through the restore permission, a deploy through run.
		needed := runAction(run)
		if !p.Can(needed, targetOf(run)) {
			return fmt.Errorf("start run %d: %w", runID, ErrForbidden)
		}
		// A run that changes another account also needs the same permission in every environment of it.
		foreign, pinnedJob, err := RunForeignChanges(ctx, tx, run)
		if err != nil {
			var unreadable *pinnedDataError
			if errors.As(err, &unreadable) {
				return fmt.Errorf("start run %d: %w", runID, &ForeignChangeError{Message: "could not work out which AWS accounts the run changes: " + err.Error()})
			}
			return fmt.Errorf("start run %d: %w", runID, err)
		}
		if err := checkForeignRun(p, needed, run.FolderID, foreign); err != nil {
			return fmt.Errorf("start run %d: %w", runID, err)
		}
		// The jobs the run starts are started with it.
		if err := checkTreeAuthority(p, needed, run); err != nil {
			return fmt.Errorf("start run %d: %w", runID, err)
		}
		treeJobs, err := TreeJobs(ctx, tx, run)
		if err != nil {
			var unreadable *pinnedDataError
			if errors.As(err, &unreadable) {
				return fmt.Errorf("start run %d: %w", runID, &ForeignChangeError{Message: "could not work out which AWS accounts the jobs the run starts change: " + err.Error()})
			}
			return fmt.Errorf("start run %d: %w", runID, err)
		}
		if err := treeForeignRun(treeJobs, p, needed); err != nil {
			return fmt.Errorf("start run %d: %w", runID, err)
		}
		// Approval rules compare the approver with whoever started the run, so the starter must be the
		// requester: otherwise a second person could start and then approve someone else's run alone.
		if p.UserID != run.RequestedBy {
			return fmt.Errorf("start run %d: %w", runID, &NotRequesterError{RunID: runID})
		}
		if run.State != "planned" {
			return fmt.Errorf("start run %d: %w: it is %s", runID, ErrWrongState, run.State)
		}
		if e.now().Sub(run.StateChangedAt) > plannedRunLifetime {
			return fmt.Errorf("start run %d: %w: it was planned more than %s ago; plan it again", runID, ErrWrongState, plannedRunLifetime)
		}
		next := "queued"
		// The stored flag is only what the code at creation knew; the pinned data decides too.
		treeNeeds := false
		for _, job := range treeJobs {
			treeNeeds = treeNeeds || job.needsApproval(run.Label)
		}
		if run.ApprovalRequired || len(ForeignApprovalEnvironments(pinnedJob, foreign)) > 0 || treeNeeds {
			next = "waiting_approval"
		}
		if err := e.moveTo(ctx, tx, run, next, "", "Started by "+displayName(p), o); err != nil {
			return err
		}
		if err := e.record(ctx, tx, &p, "run.start", runID, map[string]any{"manifest_id": run.ManifestID, "next_state": next}); err != nil {
			return err
		}
		return e.advanceAfterAction(ctx, tx, runID, o)
	})
}

// advanceAfterAction re-reads the locked run and advances it in the same
// transaction as the action, so a person's action and its first consequence
// commit together.
func (e *Engine) advanceAfterAction(ctx context.Context, tx pgx.Tx, runID int64, o *outcome) error {
	run, err := store.GetRun(ctx, tx, runID)
	if err != nil {
		return err
	}
	return e.advanceLocked(ctx, tx, run, o)
}

// Cancel records the request and advances: runs that have not started end at
// once, running ones stop their legs and settle as cancelled.
func (e *Engine) Cancel(ctx context.Context, p auth.Principal, runID int64) error {
	return e.inTx(ctx, runID, func(tx pgx.Tx, o *outcome) error {
		run, err := e.lockedRunFor(ctx, tx, p, runID, auth.Cancel)
		if err != nil {
			return fmt.Errorf("cancel run %d: %w", runID, err)
		}
		if isFinalRunState(run.State) {
			return fmt.Errorf("cancel run %d: %w: it is %s", runID, ErrWrongState, run.State)
		}
		now := e.now()
		if err := store.RequestCancel(ctx, tx, runID, p.UserID, now); err != nil {
			return err
		}
		if err := store.AppendRunLine(ctx, tx, runID, "warn", fmt.Sprintf("Cancel requested by %s while %s.", displayName(p), run.State), now); err != nil {
			return err
		}
		if err := e.record(ctx, tx, &p, "run.cancel", runID, withCardDetail(ctx, map[string]any{"state": run.State})); err != nil {
			return err
		}
		o.runChanged = true
		return e.advanceAfterAction(ctx, tx, runID, o)
	})
}

// Expire ends a run nobody acted on: a planned run after an hour, a run
// waiting for approval once its approval request has expired. Any other run is left
// alone. It is the system's doing, not a person's.
func (e *Engine) Expire(ctx context.Context, runID int64) error {
	return e.inTx(ctx, runID, func(tx pgx.Tx, o *outcome) error {
		run, err := store.LockRun(ctx, tx, runID)
		if err != nil {
			return fmt.Errorf("expire run %d: %w", runID, err)
		}
		var reason string
		switch run.State {
		case "planned":
			if e.now().Sub(run.StateChangedAt) <= plannedRunLifetime {
				return nil
			}
			reason = "nobody started the plan within " + plannedRunLifetime.String()
		case "waiting_approval":
			due, window, err := e.approvalDue(ctx, tx, run)
			if err != nil || !due {
				return err
			}
			reason = "nobody approved the plan within " + window.String()
			if err := e.expireApproval(ctx, tx, run.ID); err != nil {
				return err
			}
		default:
			return nil
		}
		if err := e.moveTo(ctx, tx, run, "expired", reason, "", o); err != nil {
			return err
		}
		return e.record(ctx, tx, nil, "run.expire", runID, map[string]any{"was": run.State})
	})
}

// Reconcile records the real outcome of an unknown leg, as found by a person.
// It never resumes the run: dependents of the leg stay skipped.
func (e *Engine) Reconcile(ctx context.Context, p auth.Principal, runID, legID int64, outcomeChoice string) error {
	if outcomeChoice != legSucceeded && outcomeChoice != legFailed {
		return fmt.Errorf("reconcile run %d: %w: outcome must be succeeded or failed, not %q", runID, store.ErrInvalid, outcomeChoice)
	}
	return e.inTx(ctx, runID, func(tx pgx.Tx, o *outcome) error {
		run, leg, err := e.unknownLegOf(ctx, tx, p, runID, legID)
		if err != nil {
			return fmt.Errorf("reconcile run %d: %w", runID, err)
		}
		now := e.now()
		if err := store.SetLegState(ctx, tx, legID, outcomeChoice, now); err != nil {
			return legMovedAsWrongState(err)
		}
		if err := store.AppendRunLine(ctx, tx, runID, "info",
			fmt.Sprintf("%s recorded the unknown %s leg for %q as %s.", displayName(p), leg.Kind, leg.Service, outcomeChoice), now); err != nil {
			return err
		}
		if err := e.record(ctx, tx, &p, "run.reconcile", runID, map[string]any{"leg_id": legID, "service": leg.Service, "outcome": outcomeChoice}); err != nil {
			return err
		}
		o.runChanged = true
		return e.advanceLocked(ctx, tx, run, o)
	})
}

// CheckAgain gives an unknown leg one more reconciliation attempt: it is
// queued again with its resume data and operations. The run stays in
// needs_reconciliation until the leg settles.
func (e *Engine) CheckAgain(ctx context.Context, p auth.Principal, runID, legID int64) error {
	return e.inTx(ctx, runID, func(tx pgx.Tx, o *outcome) error {
		run, leg, err := e.unknownLegOf(ctx, tx, p, runID, legID)
		if err != nil {
			return fmt.Errorf("check again run %d: %w", runID, err)
		}
		// The leg may write again, so a foreign change account needs what a starter needs.
		if err := e.checkForeignBeforeWriting(ctx, tx, p, run); err != nil {
			return fmt.Errorf("check again run %d: %w", runID, err)
		}
		now := e.now()
		if err := store.SetLegState(ctx, tx, legID, legQueued, now); err != nil {
			return legMovedAsWrongState(err)
		}
		if err := store.AppendRunLine(ctx, tx, runID, "info",
			fmt.Sprintf("%s asked to check the unknown %s leg for %q again.", displayName(p), leg.Kind, leg.Service), now); err != nil {
			return err
		}
		if err := e.record(ctx, tx, &p, "run.check_again", runID, map[string]any{"leg_id": legID, "service": leg.Service}); err != nil {
			return err
		}
		o.runChanged, o.legsQueued = true, true
		return e.advanceLocked(ctx, tx, run, o)
	})
}

// unknownLegOf locks the run and returns it with the named leg, after checking
// the person may restore, the run is in needs_reconciliation and the leg is
// one of its unknown legs.
func (e *Engine) unknownLegOf(ctx context.Context, tx pgx.Tx, p auth.Principal, runID, legID int64) (store.Run, store.Leg, error) {
	run, err := e.lockedRunFor(ctx, tx, p, runID, auth.Restore)
	if err != nil {
		return store.Run{}, store.Leg{}, err
	}
	if run.State != "needs_reconciliation" {
		return store.Run{}, store.Leg{}, fmt.Errorf("%w: it is %s", ErrWrongState, run.State)
	}
	legs, err := store.LegsOfRun(ctx, tx, runID)
	if err != nil {
		return store.Run{}, store.Leg{}, err
	}
	for _, l := range legs {
		if l.ID != legID {
			continue
		}
		if l.State != legUnknown {
			return store.Run{}, store.Leg{}, fmt.Errorf("%w: the leg is %s, not unknown", ErrWrongState, l.State)
		}
		return run, l, nil
	}
	return store.Run{}, store.Leg{}, fmt.Errorf("leg %d is not a leg of this run: %w", legID, store.ErrNotFound)
}

func legMovedAsWrongState(err error) error {
	if errors.Is(err, store.ErrLegMoved) {
		return fmt.Errorf("%w: the leg is no longer unknown", ErrWrongState)
	}
	return err
}

// ReleaseLocks lets an admin free the locks of a run stuck in
// needs_reconciliation without reconciling it. The run fails.
func (e *Engine) ReleaseLocks(ctx context.Context, p auth.Principal, runID int64) error {
	if !p.Admin {
		return fmt.Errorf("release locks of run %d: %w", runID, ErrForbidden)
	}
	return e.inTx(ctx, runID, func(tx pgx.Tx, o *outcome) error {
		run, err := store.LockRun(ctx, tx, runID)
		if err != nil {
			return fmt.Errorf("release locks of run %d: %w", runID, err)
		}
		if run.State != "needs_reconciliation" {
			return fmt.Errorf("release locks of run %d: %w: it is %s", runID, ErrWrongState, run.State)
		}
		legs, err := store.LegsOfRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		for _, l := range legs {
			if legActive(l.State) {
				// A leg being checked again could still resume; the locks must outlive it.
				return fmt.Errorf("release locks of run %d: %w: a leg is still %s", runID, ErrWrongState, l.State)
			}
		}
		reason := fmt.Sprintf("locks released by %s without reconciliation", displayName(p))
		held, err := store.LocksOfRun(ctx, tx, runID)
		if err != nil {
			return err
		}
		if err := e.skipHeldLegs(ctx, tx, run, legs, e.now()); err != nil {
			return err
		}
		if err := e.moveTo(ctx, tx, run, "failed", reason, "", o); err != nil {
			return err
		}
		return e.record(ctx, tx, &p, "run.release_locks", runID, map[string]any{"released": held})
	})
}
