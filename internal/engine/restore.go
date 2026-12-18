package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// restoreGroup is the selection group, and the step group, of a restore run.
const restoreGroup = "restore"

// CreateRestore plans a restore of what a finished run changed: each chosen
// service goes back to the task definition and the config copies the source
// run recorded as previous, and each published site it replaced is put back
// as far as nobody changed it since (LoadRestoreScopes says what counts as
// changed). Empty services means every service the source run changed. With autoStart the run moves on by itself once its plan is ready
// (to waiting for approval when the job needs it); without, it waits as
// planned for a person to start it.
// It needs the restore permission on the environment's current label and the
// job's current folder, and the job and environment must still exist.
func (e *Engine) CreateRestore(ctx context.Context, p auth.Principal, sourceRunID int64, services []string, via string, autoStart bool) (store.Run, error) {
	prepared, err := e.planRestore(ctx, e.db, p, sourceRunID, services, via, autoStart)
	if err != nil {
		return store.Run{}, err
	}
	var created store.Run
	err = e.inTx(ctx, 0, func(tx pgx.Tx, o *outcome) error {
		var err error
		created, err = e.insertRestore(ctx, tx, &p, prepared)
		return err
	})
	if err != nil {
		return store.Run{}, err
	}
	e.publish(ctx, created.ID, outcome{runChanged: true, legsQueued: true})
	return created, nil
}

// errNothingToRestore is wrapped by the refusal of a restore that has nothing to
// put back (or no plan to read): not a failure of the restore, just nothing to do.
var errNothingToRestore = errors.New("nothing to restore")

// nothingToRestoreError is ErrWrongState that also matches errNothingToRestore.
type nothingToRestoreError struct{ err error }

func (e nothingToRestoreError) Error() string        { return e.err.Error() }
func (e nothingToRestoreError) Unwrap() error        { return e.err }
func (e nothingToRestoreError) Is(target error) bool { return target == errNothingToRestore }

// restorePrepared is a restore that has passed every check that needs no write.
type restorePrepared struct {
	sourceRunID int64
	chosen      []string
	run         store.Run
	steps       []store.RunStep
	legs        []store.Leg
	via         string
	autoStart   bool
}

// planRestore works out the restore run CreateRestore stores and checks
// everything about it that reading can check. db is a pool, or the caller's
// transaction when the restore is made inside one.
func (e *Engine) planRestore(ctx context.Context, db store.DBTX, p auth.Principal, sourceRunID int64, services []string, via string, autoStart bool) (restorePrepared, error) {
	source, err := store.GetRun(ctx, db, sourceRunID)
	if err != nil {
		return restorePrepared{}, fmt.Errorf("restore run %d: %w", sourceRunID, err)
	}
	// A restore is authorized against the present, not the source run's old label and folder: the job may
	// have moved to another team and the environment may have been relabelled or pointed at another account.
	// Whatever is wrong with the present is only told to someone who may restore on the run's own stored
	// target; everyone else gets ErrForbidden and learns nothing about the environment.
	notRunnable := func(format string, args ...any) (restorePrepared, error) {
		if !p.Can(auth.Restore, targetOf(source)) {
			return restorePrepared{}, fmt.Errorf("restore run %d: %w", sourceRunID, ErrForbidden)
		}
		return restorePrepared{}, fmt.Errorf("restore run %d: %w: "+format, append([]any{sourceRunID, ErrNotRunnable}, args...)...)
	}
	jobSource, err := store.GetJobSource(ctx, db, source.JobSourceID)
	if errors.Is(err, store.ErrNotFound) {
		return notRunnable("the job is no longer registered")
	}
	if err != nil {
		return restorePrepared{}, fmt.Errorf("restore run %d: %w", sourceRunID, err)
	}
	snapshot, ok, err := store.ActiveSnapshot(ctx, db)
	if err != nil {
		return restorePrepared{}, fmt.Errorf("restore run %d: %w", sourceRunID, err)
	}
	if !ok {
		return notRunnable("no inventory is active")
	}
	var inventory spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
		return restorePrepared{}, fmt.Errorf("restore run %d: decode inventory: %w", sourceRunID, err)
	}
	current, known := inventory.Environment(source.Environment)
	if !known {
		return notRunnable("environment %s is no longer in the inventory", source.Environment)
	}
	if current.AWSAccount != source.AWSAccount {
		return notRunnable("environment %s now points at another AWS account", source.Environment)
	}
	target := auth.Target{Label: current.Label, Environment: source.Environment, FolderID: jobSource.FolderID}
	if !p.Can(auth.Restore, target) {
		return restorePrepared{}, fmt.Errorf("restore run %d: %w", sourceRunID, ErrForbidden)
	}
	if !isFinalRunState(source.State) {
		return restorePrepared{}, fmt.Errorf("restore run %d: %w: it is %s; restore it when it has finished", sourceRunID, ErrWrongState, source.State)
	}
	children, err := store.ChildrenOfRun(ctx, db, source.ID)
	if err != nil {
		return restorePrepared{}, fmt.Errorf("restore run %d: %w", sourceRunID, err)
	}
	if len(children) > 0 {
		// Restoring a tree (the children's restore runs in reverse order, then the
		// parent's, under one approval) is not built yet. Restoring only the parent
		// would leave the jobs it started as they are, so it is refused.
		ids := make([]string, len(children))
		for i, c := range children {
			ids[i] = fmt.Sprintf("#%d", c.ID)
		}
		return restorePrepared{}, fmt.Errorf("restore run %d: %w: it started other runs (%s); restore each of them from its own run page, last started first, then this one", sourceRunID, ErrWrongState, strings.Join(ids, ", "))
	}
	if len(source.Manifest) == 0 {
		return restorePrepared{}, nothingToRestoreError{fmt.Errorf("restore run %d: %w: it has no plan, so there is nothing to restore", sourceRunID, ErrWrongState)}
	}
	var sourceManifest manifest.Manifest
	if err := json.Unmarshal(source.Manifest, &sourceManifest); err != nil {
		return restorePrepared{}, fmt.Errorf("restore run %d: decode its plan: %w", sourceRunID, err)
	}
	scopes, err := LoadRestoreScopes(ctx, db, sourceRunID)
	if err != nil {
		return restorePrepared{}, fmt.Errorf("restore run %d: %w", sourceRunID, err)
	}
	changed := scopes.Services()
	if len(changed) == 0 {
		return restorePrepared{}, nothingToRestoreError{fmt.Errorf("restore run %d: %w: nothing in run #%d can be restored", sourceRunID, ErrWrongState, sourceRunID)}
	}
	chosen := changed
	if len(services) > 0 {
		chosen = slices.Clone(services)
		sort.Strings(chosen)
		chosen = slices.Compact(chosen)
		for _, name := range chosen {
			if !slices.Contains(changed, name) {
				return restorePrepared{}, fmt.Errorf("restore run %d: %w: the run did not change service %q", sourceRunID, store.ErrInvalid, name)
			}
		}
	}

	byName := map[string]manifest.Service{}
	for _, s := range sourceManifest.Services {
		byName[s.Name] = s
	}
	versions := map[string]string{}
	resources := map[string]bool{}
	connect := map[string]string{} // the foreign accounts the sites live in
	var sites []RestorePublishRef
	for _, name := range chosen {
		service, ok := byName[name]
		if !ok {
			return restorePrepared{}, fmt.Errorf("restore run %d: %w: the plan of run #%d has no service %q", sourceRunID, store.ErrInvalid, sourceRunID, name)
		}
		versions[name] = "" // a service that only published has no previous version
		if scopes[name].ECS {
			versions[name] = service.PreviousVersion
			if service.ECSService != "" {
				resources[service.ECSService] = true
			}
			for _, item := range service.Config {
				resources[item.Destination] = true
			}
		}
		for _, fn := range scopes[name].Lambdas {
			// The restore changes the same function the deploy did, in the run's own account.
			resources[spec.LambdaBlock{Function: fn.Function, Region: fn.Region}.LockResource(source.AWSAccount)] = true
		}
		for _, sw := range scopes[name].Origins {
			// The restore changes the same distribution the switch did, under the lock the switch took.
			account, ok := spec.DistributionAccount(sw.Distribution)
			lock := spec.Step{Use: RestoreCFOriginUse, Distribution: sw.Distribution}.DistributionLock()
			if !ok || lock == "" {
				return restorePrepared{}, fmt.Errorf("restore run %d: %w: step %q of %q switched a distribution that is not an ARN", sourceRunID, store.ErrInvalid, sw.Step, name)
			}
			resources[lock] = true
			sites = append(sites, RestorePublishRef{Service: name, SourceStep: sw.Step, Account: account, Name: RestoreCFOriginStepName(sw.Step)})
			if account != source.AWSAccount {
				connect[account] = fmt.Sprintf("the account of the distribution of %s of %s", RestoreCFOriginStepName(sw.Step), name)
			}
		}
		for _, record := range RecordRestores(scopes[name].Records) {
			// The restore changes the same record the run did, under the lock the run took, in the zone's account.
			step := spec.Step{Use: RestoreRoute53RecordUse, Zone: record.Zone, Record: record.Name, RecordType: record.Type}
			account := record.Account
			if account == "" {
				account = source.AWSAccount
			}
			if account != source.AWSAccount {
				step.ZoneAccount = account
			}
			lock := step.RecordLock(source.AWSAccount)
			// An action nobody classified must not slip through unchecked: the account it changes is read from the step.
			class, classErr := step.ChangeClass()
			if lock == "" || classErr != nil || class != spec.MayChangeNamedAccount {
				return restorePrepared{}, fmt.Errorf("restore run %d: %w: step %q of %q changed a record that cannot be restored", sourceRunID, store.ErrInvalid, record.FirstStep, name)
			}
			resources[lock] = true
			for _, changed := range step.ChangedAccounts() {
				sites = append(sites, RestorePublishRef{Service: name, SourceStep: record.FirstStep, Account: changed, Name: RestoreRoute53RecordStepName(record.FirstStep)})
				if changed != source.AWSAccount {
					connect[changed] = fmt.Sprintf("the account of the zone of %s of %s", RestoreRoute53RecordStepName(record.FirstStep), name)
				}
			}
		}
		for _, site := range scopes[name].Publishes {
			plan, found := sourcePlanOf(sourceManifest, name, site.Step)
			if !found || plan.To == "" || plan.ToAccount == "" {
				return restorePrepared{}, fmt.Errorf("restore run %d: %w: the plan of run #%d has no destination for step %q of %q", sourceRunID, store.ErrInvalid, sourceRunID, site.Step, name)
			}
			resources[plan.To] = true // the lock on the destination prefix, as the publish took it
			sites = append(sites, RestorePublishRef{Service: name, SourceStep: site.Step, Account: plan.ToAccount})
			if plan.ToAccount != source.AWSAccount {
				connect[plan.ToAccount] = fmt.Sprintf("the destination account of %s of %s", RestorePublishStepName(site.Step), name)
			}
		}
	}

	// A restore of a site changes the destination's account, which the job may not be allowed to run in
	// (a foreign change account, as for a deploy; the permission needed in each environment is restore).
	var foreign []spec.ForeignChange
	if len(sites) > 0 {
		var pinnedJob spec.Job
		if err := json.Unmarshal(source.JobSnapshot, &pinnedJob); err != nil {
			return restorePrepared{}, fmt.Errorf("restore run %d: decode the job snapshot: %w", sourceRunID, err)
		}
		pinnedSnapshot, err := store.SnapshotByID(ctx, db, source.InventorySnapshotID)
		if err != nil {
			return restorePrepared{}, fmt.Errorf("restore run %d: %w: the inventory the run was planned against: %w", sourceRunID, ErrNotRunnable, err)
		}
		var pinnedInventory spec.Inventory
		if err := json.Unmarshal(pinnedSnapshot.Inventory, &pinnedInventory); err != nil {
			return restorePrepared{}, fmt.Errorf("restore run %d: decode the inventory snapshot: %w", sourceRunID, err)
		}
		pinnedEnvironment, ok := pinnedInventory.Environment(source.Environment)
		if !ok {
			return restorePrepared{}, fmt.Errorf("restore run %d: %w: environment %s is not in the inventory the run was planned against", sourceRunID, ErrNotRunnable, source.Environment)
		}
		foreign = RestoreForeignChanges(pinnedJob, pinnedInventory, pinnedEnvironment, sites)
		if err := checkForeignRun(p, auth.Restore, jobSource.FolderID, foreign); err != nil {
			return restorePrepared{}, fmt.Errorf("restore run %d: %w", sourceRunID, err)
		}
	}

	// A restore touches no ECR repository, so only the accounts it writes to must be connected.
	if err := e.checkAccountsConnected(ctx, db, current, nil, spec.Inventory{}, connect); err != nil {
		return restorePrepared{}, err
	}

	// Approval follows what the job requires now (its last good version, even while its YAML has problems,
	// so a restore works while the job is broken). With no good version there is no rule to trust: ask.
	approvalRequired := true
	if len(jobSource.LastGood) > 0 {
		var job spec.Job
		if err := json.Unmarshal(jobSource.LastGood, &job); err != nil {
			return restorePrepared{}, fmt.Errorf("restore run %d: decode the job's current version: %w", sourceRunID, err)
		}
		approvalRequired = needsApproval(job, current.Label)
	}
	selectionJSON, err := json.Marshal(Selection{restoreGroup: {Services: versions}})
	if err != nil {
		return restorePrepared{}, fmt.Errorf("restore run %d: encode selection: %w", sourceRunID, err)
	}

	now := e.now()
	steps, legs := restorePlan(chosen, versions, scopes, now)
	steps = withChangedAccounts(steps, foreign)
	parent := source.ID
	run := store.Run{
		Kind: "restore", ParentRunID: &parent,
		JobSourceID: source.JobSourceID, JobID: source.JobID, JobSnapshot: source.JobSnapshot,
		InventoryCommit: source.InventoryCommit, JobCommit: source.JobCommit, InventorySnapshotID: source.InventorySnapshotID,
		Environment: source.Environment, Label: current.Label, AWSAccount: source.AWSAccount, FolderID: jobSource.FolderID,
		Selection: selectionJSON, LockResources: sortedKeys(resources),
		ApprovalRequired: approvalRequired, AutoStart: autoStart,
		State: "resolving", RequestedBy: p.UserID, Via: via, CreatedAt: now,
	}
	return restorePrepared{sourceRunID: sourceRunID, chosen: chosen, run: run, steps: steps, legs: legs, via: via, autoStart: autoStart}, nil
}

// insertRestore stores a prepared restore in the caller's transaction: it
// enforces the open-run caps, attaches the freezes, inserts the run and its
// first line and audits it as run.restore. p is the person who asked for the
// restore; nil means Yumdrake did, on behalf of the run's requester (the
// automatic restore of a failed run), and the audit entry says so.
func (e *Engine) insertRestore(ctx context.Context, tx pgx.Tx, p *auth.Principal, prepared restorePrepared) (store.Run, error) {
	now := e.now()
	sourceRunID, chosen, run, legs := prepared.sourceRunID, prepared.chosen, prepared.run, prepared.legs
	if err := e.checkOpenRunCaps(ctx, tx, run.RequestedBy, run.Environment); err != nil {
		return store.Run{}, fmt.Errorf("restore run %d: %w", sourceRunID, err)
	}
	if err := e.attachFreezes(ctx, tx, legs, now); err != nil {
		return store.Run{}, fmt.Errorf("restore run %d: %w", sourceRunID, err)
	}
	created, err := store.InsertRun(ctx, tx, run, prepared.steps, legs)
	if err != nil {
		return store.Run{}, fmt.Errorf("restore run %d: %w", sourceRunID, err)
	}
	var line string
	detail := map[string]any{"source_run_id": sourceRunID, "services": chosen, "via": prepared.via, "auto_start": prepared.autoStart}
	if p != nil {
		line = fmt.Sprintf("Restore of run #%d created by %s for %s; working out the plan.", sourceRunID, displayName(*p), strings.Join(chosen, ", "))
	} else {
		line = fmt.Sprintf("Restore of run #%d started automatically because the run failed (on_failure.restore), for %s; working out the plan.", sourceRunID, strings.Join(chosen, ", "))
		detail["automatic"] = true
		detail["requested_by"] = run.RequestedBy
	}
	if err := store.AppendRunLine(ctx, tx, created.ID, "info", line, now); err != nil {
		return store.Run{}, err
	}
	if err := audit.Record(ctx, tx, p, now, audit.Event{
		Action: "run.restore", TargetType: "run", TargetID: fmt.Sprint(created.ID), Detail: detail,
	}); err != nil {
		return store.Run{}, err
	}
	return created, nil
}

// restorePlan is the generated steps of a restore and their legs: the queued
// resolve leg, then a pending leg of each step for each service it applies
// to. The config and deploy steps cover the services that copied config or
// deployed; each publish step of the run being restored has a step of its own
// for the services that ran it. Publish restores need nothing else: they are
// independent of the deploy of the same service. The steps set no MaxParallel
// (0 means no limit, as decide.go reads it) and no Timeout (0, as for a job
// step that sets none).
func restorePlan(services []string, versions map[string]string, scopes RestoreScopes, now time.Time) ([]store.RunStep, []store.Leg) {
	needs := func(list []spec.Need) []byte {
		encoded, err := json.Marshal(list)
		if err != nil { // a slice of plain structs cannot fail to encode
			panic(fmt.Sprintf("encode needs: %v", err))
		}
		return encoded
	}
	queuedAt := now
	legs := []store.Leg{{Kind: "resolve", State: legQueued, QueuedAt: &queuedAt}}
	var steps []store.RunStep
	addStep := func(step store.RunStep, applies func(name string) bool) {
		step.Position, step.GroupID = len(steps), restoreGroup
		stepIndex := int64(len(steps))
		steps = append(steps, step)
		for _, name := range services {
			if applies(name) {
				legs = append(legs, store.Leg{StepID: &stepIndex, Kind: "step", Service: name, Version: versions[name], State: legPending})
			}
		}
	}
	hasECS := func(name string) bool { return scopes[name].ECS }
	if slices.ContainsFunc(services, hasECS) {
		addStep(store.RunStep{Name: "restore-config", Use: "copy-config", Needs: needs([]spec.Need{})}, hasECS)
		addStep(store.RunStep{Name: "restore-deploy", Use: "ecs-deploy", Needs: needs([]spec.Need{{Step: "restore-config", Scope: "service"}})}, hasECS)
	}
	sites := map[string]bool{}
	for _, name := range services {
		for _, site := range scopes[name].Publishes {
			sites[site.Step] = true
		}
	}
	for _, sourceStep := range sortedKeys(sites) {
		ran := func(name string) bool {
			return slices.ContainsFunc(scopes[name].Publishes, func(site PublishSource) bool { return site.Step == sourceStep })
		}
		addStep(store.RunStep{Name: RestorePublishStepName(sourceStep), Use: RestorePublishUse, Needs: needs([]spec.Need{})}, ran)
	}
	functions := map[string]bool{}
	for _, name := range services {
		for _, fn := range scopes[name].Lambdas {
			functions[fn.Step] = true
		}
	}
	for _, sourceStep := range sortedKeys(functions) {
		ran := func(name string) bool {
			return slices.ContainsFunc(scopes[name].Lambdas, func(fn LambdaSource) bool { return fn.Step == sourceStep })
		}
		addStep(store.RunStep{Name: RestoreLambdaStepName(sourceStep), Use: RestoreLambdaUse, Needs: needs([]spec.Need{})}, ran)
	}
	// Steps on one distribution take turns: each update is guarded by the one
	// version of the distribution's configuration, and the one before it moved it.
	switched := map[string]string{} // source step -> distribution
	for _, name := range services {
		for _, sw := range scopes[name].Origins {
			switched[sw.Step] = sw.Distribution
		}
	}
	lastOn := map[string]string{} // distribution -> the restore step before
	for _, sourceStep := range sortedKeys(switched) {
		ran := func(name string) bool {
			return slices.ContainsFunc(scopes[name].Origins, func(sw OriginSource) bool { return sw.Step == sourceStep })
		}
		after := []spec.Need{}
		if prev := lastOn[switched[sourceStep]]; prev != "" {
			after = append(after, spec.Need{Step: prev, Scope: "step"})
		}
		step := RestoreCFOriginStepName(sourceStep)
		addStep(store.RunStep{Name: step, Use: RestoreCFOriginUse, Needs: needs(after)}, ran)
		lastOn[switched[sourceStep]] = step
	}
	// One step per record set and service, named for the first step that changed it. Records are
	// independent of each other (each has its own lock), so the steps need nothing.
	recordSteps := map[string]bool{}
	for _, name := range services {
		for _, record := range RecordRestores(scopes[name].Records) {
			recordSteps[record.FirstStep] = true
		}
	}
	for _, sourceStep := range sortedKeys(recordSteps) {
		ran := func(name string) bool {
			return slices.ContainsFunc(RecordRestores(scopes[name].Records), func(r RecordRestore) bool { return r.FirstStep == sourceStep })
		}
		addStep(store.RunStep{Name: RestoreRoute53RecordStepName(sourceStep), Use: RestoreRoute53RecordUse, Needs: needs([]spec.Need{})}, ran)
	}
	return steps, legs
}

// RerunSelection works out what re-running a finished deploy's failed
// services means: the job source and environment of the run, and a selection
// of its services that failed, were skipped or were cancelled, each at the
// version it had. The caller creates a normal run from it.
func (e *Engine) RerunSelection(ctx context.Context, p auth.Principal, sourceRunID int64) (jobSourceID int64, envName string, sel Selection, err error) {
	source, err := store.GetRun(ctx, e.db, sourceRunID)
	if err != nil {
		return 0, "", nil, fmt.Errorf("re-run failed services of run %d: %w", sourceRunID, err)
	}
	if !p.Can(auth.Run, targetOf(source)) {
		return 0, "", nil, fmt.Errorf("re-run failed services of run %d: %w", sourceRunID, ErrForbidden)
	}
	if !isFinalRunState(source.State) {
		return 0, "", nil, fmt.Errorf("re-run failed services of run %d: %w: it is %s", sourceRunID, ErrWrongState, source.State)
	}
	if source.Kind != "deploy" {
		parent := int64(0)
		if source.ParentRunID != nil {
			parent = *source.ParentRunID
		}
		return 0, "", nil, fmt.Errorf("re-run failed services of run %d: %w: re-run a restore by restoring run #%d again", sourceRunID, ErrWrongState, parent)
	}
	legs, err := store.LegsOfRun(ctx, e.db, sourceRunID)
	if err != nil {
		return 0, "", nil, fmt.Errorf("re-run failed services of run %d: %w", sourceRunID, err)
	}
	steps, err := store.StepsOfRun(ctx, e.db, sourceRunID)
	if err != nil {
		return 0, "", nil, fmt.Errorf("re-run failed services of run %d: %w", sourceRunID, err)
	}
	afterwards := afterStepPhases(steps) // the new run has the after-steps of its own; these say nothing about the services
	allowed := allowedStepIDs(steps)     // a leg allowed to fail did not fail its service: it is not run again
	versions := map[string]string{}      // the version of each service with a leg that did not succeed
	runJobSteps := map[int64]bool{}
	approvalSteps := map[int64]string{} // approval steps by id: a gate, not a service
	for _, s := range steps {
		runJobSteps[s.ID] = s.Use == "run-job"
		if s.Use == "approval" {
			approvalSteps[s.ID] = s.Name
		}
	}
	unfinishedChild, unfinishedGate := "", ""
	for _, leg := range legs {
		if isAfterLeg(leg, afterwards) || isAllowedFailure(leg, allowed) {
			continue
		}
		if leg.StepID != nil && runJobSteps[*leg.StepID] {
			// Not a service: the new run starts the job again only when the earlier
			// run of it did not succeed (see dropSucceededRunJobs).
			if leg.State != legSucceeded && unfinishedChild == "" {
				if child, found, err := store.ChildOfLeg(ctx, e.db, leg.ID); err == nil && found {
					unfinishedChild = fmt.Sprintf("run #%d of job %s did not succeed", child.ID, child.JobID)
				} else {
					unfinishedChild = "a job it starts did not run"
				}
			}
			continue
		}
		if leg.StepID != nil && approvalSteps[*leg.StepID] != "" {
			// Not a service: a new run asks again. It is a reason to refuse only when nothing else is left.
			if leg.State != legSucceeded && unfinishedGate == "" {
				unfinishedGate = approvalSteps[*leg.StepID]
			}
			continue
		}
		if leg.Kind == "step" && (leg.State == legFailed || leg.State == legSkipped || leg.State == legCancelled) {
			versions[leg.Service] = leg.Version
		}
	}
	if len(versions) == 0 {
		why := ""
		for _, leg := range legs {
			if isAfterLeg(leg, afterwards) && leg.State == legFailed {
				// The steps that run after the run are planned again with the new run,
				// whatever it re-runs: a run of the ordinary steps would change nothing.
				why = "; only steps that run after the run (on_failure, on_success, always) failed, and they are not re-run on their own"
				break
			}
		}
		if unfinishedChild != "" {
			why = "; only a job the run starts did not succeed (" + unfinishedChild + "): run that job again from its own run"
		}
		if unfinishedGate != "" && unfinishedChild == "" {
			why = fmt.Sprintf("; only the approval step %s did not succeed; start a new run", unfinishedGate)
		}
		return 0, "", nil, fmt.Errorf("re-run failed services of run %d: %w: no service of run #%d failed, was skipped or was cancelled%s", sourceRunID, ErrWrongState, sourceRunID, why)
	}
	var original Selection
	if err := json.Unmarshal(source.Selection, &original); err != nil {
		return 0, "", nil, fmt.Errorf("re-run failed services of run %d: decode its selection: %w", sourceRunID, err)
	}
	sel = Selection{}
	for groupID, choice := range original {
		kept := map[string]string{}
		for name := range choice.Services {
			if version, again := versions[name]; again {
				kept[name] = version
			}
		}
		if len(kept) > 0 {
			sel[groupID] = GroupSelection{Version: choice.Version, ConfigBranch: choice.ConfigBranch, Services: kept}
		}
	}
	return source.JobSourceID, source.Environment, sel, nil
}

// CreateRerun creates the normal run RerunSelection describes, as a child of
// the source run. It is planned like any run and starts by itself only when
// autoStart is set.
func (e *Engine) CreateRerun(ctx context.Context, p auth.Principal, sourceRunID int64, via string, autoStart bool) (store.Run, error) {
	jobSourceID, envName, sel, err := e.RerunSelection(ctx, p, sourceRunID)
	if err != nil {
		return store.Run{}, err
	}
	// The inputs the source run was planned with are used again, and checked
	// against the job the new run is planned from (it may have changed).
	source, err := store.GetRun(ctx, e.db, sourceRunID)
	if err != nil {
		return store.Run{}, fmt.Errorf("re-run failed services of run %d: %w", sourceRunID, err)
	}
	inputs, err := DecodeInputs(source.Inputs)
	if err != nil {
		return store.Run{}, fmt.Errorf("re-run failed services of run %d: %w", sourceRunID, err)
	}
	return e.createRerun(ctx, p, jobSourceID, envName, sel, inputs, via, autoStart, source)
}

// createRerun is create for a re-run: a run-job step whose job the source run
// ran to success is not started again, so a release does not redo the part
// that went well. It is skipped in the new run, with its pinned job left out.
func (e *Engine) createRerun(ctx context.Context, p auth.Principal, jobSourceID int64, envName string, sel Selection, inputs map[string]string, via string, autoStart bool, source store.Run) (store.Run, error) {
	steps, err := store.StepsOfRun(ctx, e.db, source.ID)
	if err != nil {
		return store.Run{}, err
	}
	legs, err := store.LegsOfRun(ctx, e.db, source.ID)
	if err != nil {
		return store.Run{}, err
	}
	succeeded := map[string]int64{}
	nameOf := map[int64]store.RunStep{}
	for _, s := range steps {
		nameOf[s.ID] = s
	}
	for _, l := range legs {
		if l.StepID != nil && nameOf[*l.StepID].Use == "run-job" && l.State == legSucceeded {
			if child, found, err := store.ChildOfLeg(ctx, e.db, l.ID); err == nil && found {
				succeeded[nameOf[*l.StepID].Name] = child.ID
			}
		}
	}
	// The children the re-run leaves out are not planned again, so their requires entries are not asked.
	skip := map[string]bool{}
	for step := range succeeded {
		skip[step] = true
	}
	prepared, err := e.prepareRun(ctx, e.db, p, jobSourceID, envName, sel, inputs, true, skip)
	if err != nil {
		return store.Run{}, err
	}
	prepared = dropSucceededRunJobs(prepared, succeeded)
	var created store.Run
	err = e.inTx(ctx, 0, func(tx pgx.Tx, o *outcome) error {
		created, err = e.createIn(ctx, tx, prepared, p, via, autoStart, &source.ID, nil, nil, "")
		return err
	})
	if err != nil {
		return store.Run{}, err
	}
	e.publish(ctx, created.ID, outcome{runChanged: true, legsQueued: true})
	return created, nil
}
