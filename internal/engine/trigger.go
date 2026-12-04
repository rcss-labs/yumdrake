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
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

const (
	// TriggerPollEvery is how often a switched-on new-version trigger looks at its versions.
	TriggerPollEvery = 2 * time.Minute
	// triggerPollLease is how long a claimed trigger is left alone by the other orchestrators.
	triggerPollLease = 5 * time.Minute
	// triggerBatch is how many due triggers one sweep looks at.
	triggerBatch = 20
	// maxPollBackoff is the longest wait after repeated failures to list versions.
	maxPollBackoff = 30 * time.Minute
	// maxBaseline bounds the versions a trigger remembers.
	maxBaseline = 1000
	// keepTriggerFirings is how many firings a trigger keeps.
	keepTriggerFirings = 200
)

// VersionLister lists the versions of a job's services as the Run form does;
// *versions.Service is one.
type VersionLister interface {
	ForJob(ctx context.Context, job spec.Job, inv spec.Inventory, envName string) (versions.JobVersions, error)
}

// TriggerRefusedError means a trigger's firing was refused and recorded; the
// reason is worded for the trigger's page and for the caller of a webhook.
type TriggerRefusedError struct {
	Reason string
	// Inactive is true when the trigger is switched off or paused, a conflict
	// rather than a problem with the request.
	Inactive bool
}

func (e *TriggerRefusedError) Error() string { return e.Reason }

// ErrNoSuchTrigger means the trigger is not there.
var ErrNoSuchTrigger = errors.New("no such trigger")

// loadJob reads the job a source holds and the active inventory, with db.
func loadJob(ctx context.Context, db store.DBTX, jobSourceID int64) (store.JobSource, spec.Job, spec.Inventory, error) {
	source, err := store.GetJobSource(ctx, db, jobSourceID)
	if err != nil {
		return store.JobSource{}, spec.Job{}, spec.Inventory{}, err
	}
	var job spec.Job
	if len(source.LastGood) == 0 || json.Unmarshal(source.LastGood, &job) != nil {
		return source, spec.Job{}, spec.Inventory{}, fmt.Errorf("%w: the job has no readable definition", ErrNotRunnable)
	}
	snapshot, ok, err := store.ActiveSnapshot(ctx, db)
	if err != nil {
		return source, job, spec.Inventory{}, err
	}
	if !ok {
		return source, job, spec.Inventory{}, fmt.Errorf("%w: no inventory is active", ErrNotRunnable)
	}
	var inventory spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
		return source, job, spec.Inventory{}, fmt.Errorf("decode active inventory: %w", err)
	}
	return source, job, inventory, nil
}

// declaredTrigger finds the trigger in the job's definition and checks it is
// still the one its owner switched on. The reason is "" when it is.
func declaredTrigger(job spec.Job, t store.Trigger) (spec.Trigger, string) {
	declared, ok := job.Trigger(t.Name)
	switch {
	case !ok:
		return declared, "the trigger is no longer in the job's file"
	case declared.Definition(job) != t.Definition:
		return declared, "the trigger's definition changed; switch it on again to accept the change"
	}
	return declared, ""
}

// selectionFor builds the selection a trigger's run uses: every group the
// trigger covers, with all of its services that exist in the environment,
// each at the version given for the group. Groups that take no version have
// none to give.
func selectionFor(job spec.Job, inv spec.Inventory, env string, versionOf map[string]string) []byte {
	type choice struct {
		Version  string            `json:"version"`
		Services map[string]string `json:"services"`
	}
	services := job.ServicesIn(env, inv)
	selection := map[string]choice{}
	for _, group := range job.Groups {
		version, given := versionOf[group.ID]
		if job.GroupNeedsVersion(group.ID) && !given {
			continue
		}
		members := map[string]string{}
		for _, name := range services[group.ID] {
			members[name] = ""
		}
		selection[group.ID] = choice{Version: version, Services: members}
	}
	for group, version := range versionOf { // a name the job lacks is reported by the plan
		if _, known := job.Group(group); !known {
			selection[group] = choice{Version: version, Services: map[string]string{}}
		}
	}
	encoded, _ := json.Marshal(selection) // maps of texts always encode
	return encoded
}

// ---- new-version ----

// lookOutcome is what a look changes.
type lookOutcome struct {
	Baseline []string
	// Pending is the version waiting to start ("" for none).
	Pending string
	// Skipped are versions that appeared and will not start a run, with why.
	Skipped []skippedVersion
}

type skippedVersion struct{ Version, Reason string }

// stepLook decides what a look at the group's versions does. eligible is the
// versions that exist for every service of the group and match, newest first.
// A nil baseline is the first look after switching on: it records and starts
// nothing. Later, versions not in the baseline are new: the newest becomes the
// one waiting version (replacing an older waiting one), the others are skipped.
// A new version that sorts older than one already seen starts nothing.
func stepLook(baseline []string, firstLook bool, pending string, eligible []string) lookOutcome {
	known := make(map[string]bool, len(baseline))
	for _, v := range baseline {
		known[v] = true
	}
	next := slices.Clone(eligible)
	for _, v := range baseline {
		if !slices.Contains(next, v) && len(next) < maxBaseline {
			next = append(next, v)
		}
	}
	if len(next) > maxBaseline {
		next = next[:maxBaseline]
	}
	out := lookOutcome{Baseline: next, Pending: pending}
	if firstLook {
		out.Pending = ""
		return out
	}
	var fresh []string
	for _, v := range eligible {
		if !known[v] {
			fresh = append(fresh, v)
		}
	}
	if len(fresh) == 0 {
		return out
	}
	if fresh[0] != eligible[0] {
		// Everything new sorts older than a version already seen (a hotfix of an
		// older line): it is known from now on, but a deployment would go backwards.
		for _, v := range fresh {
			out.Skipped = append(out.Skipped, skippedVersion{v, fmt.Sprintf("not started: %s is older than %s", v, eligible[0])})
		}
		return out
	}
	if pending != "" {
		out.Skipped = append(out.Skipped, skippedVersion{pending, fmt.Sprintf("it was waiting for the previous run to finish, and %s came first", fresh[0])})
	}
	out.Pending = fresh[0]
	for _, v := range fresh[1:] {
		out.Skipped = append(out.Skipped, skippedVersion{v, fmt.Sprintf("%s, a newer version, is used instead", fresh[0])})
	}
	return out
}

// eligibleVersions are the versions of the trigger's group that exist for every
// service and match, newest first. problem is set when a service could not be listed.
func eligibleVersions(t spec.Trigger, listed versions.JobVersions) (eligible []string, problem string) {
	group, ok := listed.Groups[t.Group]
	if !ok {
		return nil, fmt.Sprintf("group %s was not listed", t.Group)
	}
	if len(group.Unavailable) > 0 {
		names := make([]string, 0, len(group.Unavailable))
		for name := range group.Unavailable {
			names = append(names, name)
		}
		sort.Strings(names)
		return nil, fmt.Sprintf("the versions of %s could not be listed: %s", names[0], group.Unavailable[names[0]])
	}
	pattern, _ := t.MatchPattern()
	for _, v := range group.Common {
		if t.Match == "" || (pattern != nil && pattern.MatchString(v)) {
			eligible = append(eligible, v)
		}
	}
	return eligible, ""
}

// FirstLookBaseline is the first look at a trigger's group, made when it is
// switched on: the JSON list of every eligible version that exists now, so
// that only a version published later starts a run. The error is the reason
// the versions cannot be used.
func FirstLookBaseline(declared spec.Trigger, listed versions.JobVersions) ([]byte, error) {
	eligible, problem := eligibleVersions(declared, listed)
	if problem != "" {
		return nil, errors.New(problem)
	}
	encoded, _ := json.Marshal(stepLook(nil, true, "", eligible).Baseline) // a list of texts always encodes
	return encoded, nil
}

// newestForOtherGroups gives each other group that needs a version its newest listed version.
func newestForOtherGroups(job spec.Job, listed versions.JobVersions, own, ownVersion string) (map[string]string, string) {
	chosen := map[string]string{own: ownVersion}
	for _, group := range job.Groups {
		if group.ID == own || !job.GroupNeedsVersion(group.ID) {
			continue
		}
		common := listed.Groups[group.ID].Common
		if len(common) == 0 {
			return nil, fmt.Sprintf("group %s has no version to use next to %s", group.ID, ownVersion)
		}
		chosen[group.ID] = common[0]
	}
	return chosen, ""
}

// PollTriggers looks at the versions of every due new-version trigger and
// starts the run each one is owed. A listing is made once per job and
// environment however many triggers share it. Each trigger is claimed with a
// lease first, so two orchestrators do not look at the same one, and a failure
// of one never stops the others.
func (e *Engine) PollTriggers(ctx context.Context) error {
	if e.versions == nil {
		return nil
	}
	now := e.now()
	claimed, err := store.ClaimDueTriggers(ctx, e.db, now, triggerBatch, triggerPollLease)
	if err != nil {
		return err
	}
	type source struct {
		jobSourceID int64
		env         string
	}
	listings := map[source]struct {
		listed versions.JobVersions
		err    error
	}{}
	for _, t := range claimed {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		key := source{t.JobSourceID, t.Environment}
		found, done := listings[key]
		if !done {
			found.listed, found.err = e.listFor(ctx, t)
			listings[key] = found
		}
		if err := e.applyLook(ctx, t, found.listed, found.err); err != nil && ctx.Err() == nil {
			e.log.Error("could not apply a look at a trigger", "trigger_id", t.ID, "error", err.Error())
		}
	}
	return nil
}

// listFor lists the versions of the trigger's job in its environment.
func (e *Engine) listFor(ctx context.Context, t store.Trigger) (versions.JobVersions, error) {
	_, job, inv, err := loadJob(ctx, e.db, t.JobSourceID)
	if err != nil {
		return versions.JobVersions{}, err
	}
	if e.versions == nil {
		return versions.JobVersions{}, errors.New("version lists are not available")
	}
	return e.versions.ForJob(ctx, job, inv, t.Environment)
}

// applyLook records the result of a look and starts the run that is owed, in
// one transaction that holds the trigger's row.
func (e *Engine) applyLook(ctx context.Context, claimed store.Trigger, listed versions.JobVersions, listErr error) error {
	tx, err := e.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	now := e.now()
	t, err := store.LockTriggerForUpdate(ctx, tx, claimed.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if t.State != "active" || t.Definition != claimed.Definition || t.OwnerID != claimed.OwnerID {
		return nil // switched off, paused or switched on again since it was claimed
	}
	_, job, inventory, err := loadJob(ctx, tx, t.JobSourceID)
	if err != nil {
		return e.saveLookFailure(ctx, tx, t, err.Error(), now)
	}
	declared, changed := declaredTrigger(job, t)
	if changed != "" {
		if err := store.SetTriggerState(ctx, tx, t.ID, "off", "", changed); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if listErr != nil {
		return e.saveLookFailure(ctx, tx, t, "the versions could not be listed: "+listErr.Error(), now)
	}
	eligible, problem := eligibleVersions(declared, listed)
	if problem != "" {
		return e.saveLookFailure(ctx, tx, t, problem, now)
	}
	var baseline []string
	if t.Baseline != nil {
		if err := json.Unmarshal(t.Baseline, &baseline); err != nil {
			return err
		}
	}
	step := stepLook(baseline, t.Baseline == nil, t.Pending, eligible)
	for _, skipped := range step.Skipped {
		if err := e.recordTriggerFiring(ctx, tx, t, store.TriggerFiring{Outcome: "skipped", Reason: skipped.Reason, Detail: skipped.Version}, now); err != nil {
			return err
		}
	}
	look := store.TriggerLook{NextPollAt: now.Add(TriggerPollEvery), Pending: step.Pending}
	look.Baseline, _ = json.Marshal(step.Baseline)
	if step.Pending != "" {
		open, err := e.triggerRunOpen(ctx, tx, t)
		if err != nil {
			return err
		}
		if !open {
			runID, err := e.startPending(ctx, tx, t, declared, job, inventory, listed, step.Pending, now)
			if err != nil {
				return err
			}
			look.Pending = ""
			if runID != 0 {
				look.LastRunID = &runID
			}
			if err := store.SaveTriggerLook(ctx, tx, t.ID, look); err != nil {
				return err
			}
			if err := tx.Commit(ctx); err != nil {
				return err
			}
			if runID != 0 {
				e.publish(ctx, runID, outcome{runChanged: true, legsQueued: true})
			}
			return nil
		}
	}
	if err := store.SaveTriggerLook(ctx, tx, t.ID, look); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// startPending creates the run for the waiting version, or records why not. It
// returns the run's id, or 0 when the firing was refused.
func (e *Engine) startPending(ctx context.Context, tx pgx.Tx, t store.Trigger, declared spec.Trigger, job spec.Job, inv spec.Inventory, listed versions.JobVersions, version string, now time.Time) (int64, error) {
	chosen, problem := newestForOtherGroups(job, listed, declared.Group, version)
	if problem != "" {
		return 0, e.recordTriggerFiring(ctx, tx, t, store.TriggerFiring{Outcome: "refused", Reason: problem, Detail: version}, now)
	}
	return e.runForTrigger(ctx, tx, t, declared, selectionFor(job, inv, t.Environment, chosen), t.Inputs, "version "+version, now)
}

// runForTrigger creates the run as the owner and records the firing. The
// trigger's inputs may be completed or replaced by given (a webhook's).
func (e *Engine) runForTrigger(ctx context.Context, tx pgx.Tx, t store.Trigger, declared spec.Trigger, selection, inputs []byte, detail string, now time.Time) (int64, error) {
	id, reason, err := e.startAsOwner(ctx, tx, ownerRun{
		OwnerID: t.OwnerID, JobSourceID: t.JobSourceID, Environment: t.Environment, Selection: selection, Inputs: inputs,
		AllowApproval: declared.AllowApproval, Via: "trigger", TriggerID: &t.ID, Name: t.Name,
	})
	if err != nil {
		if isTransient(err) || ctx.Err() != nil {
			return 0, err
		}
		e.log.Error("could not create the run of a trigger", "trigger_id", t.ID, "error", err.Error())
		reason = internalErrorReason
	}
	firing := store.TriggerFiring{Outcome: "created", Detail: detail}
	if reason != "" {
		firing.Outcome, firing.Reason = "refused", reason
	}
	if id != 0 {
		firing.RunID = &id
	}
	return id, e.recordTriggerFiring(ctx, tx, t, firing, now)
}

func (e *Engine) recordTriggerFiring(ctx context.Context, tx pgx.Tx, t store.Trigger, f store.TriggerFiring, now time.Time) error {
	f.TriggerID, f.FiredAt = t.ID, now
	if err := store.RecordTriggerFiring(ctx, tx, f); err != nil {
		return err
	}
	auditDetail := map[string]any{"trigger_id": t.ID, "trigger": t.Name, "outcome": f.Outcome}
	if f.RunID != nil {
		auditDetail["run_id"] = *f.RunID
	} else {
		auditDetail["reason"] = f.Reason
	}
	if err := audit.Record(ctx, tx, nil, now, audit.Event{Action: "trigger.fire", TargetType: "trigger", TargetID: fmt.Sprint(t.ID), Detail: auditDetail}); err != nil {
		return err
	}
	return store.PruneTriggerFirings(ctx, tx, keepTriggerFirings)
}

// triggerRunOpen reports whether the run the trigger started last is unfinished,
// or is being restored automatically after it failed.
func (e *Engine) triggerRunOpen(ctx context.Context, tx pgx.Tx, t store.Trigger) (bool, error) {
	if t.LastRunID == nil {
		return false, nil
	}
	run, err := store.GetRun(ctx, tx, *t.LastRunID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !isFinalRunState(run.State) {
		return true, nil
	}
	// A failed run may have asked for an automatic restore (on_failure): it is a
	// run of its own, not the trigger's, but it still changes the same services,
	// so the trigger's next run waits for it as well.
	var restoring bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs WHERE parent_run_id = $1 AND via = $2 AND state NOT IN `+store.FinalRunStatesSQL+`)`,
		run.ID, ViaOnFailure).Scan(&restoring)
	return restoring, err
}

// saveLookFailure keeps the error on the trigger and waits longer before the
// next look, up to maxPollBackoff.
func (e *Engine) saveLookFailure(ctx context.Context, tx pgx.Tx, t store.Trigger, message string, now time.Time) error {
	failures := t.PollFailures + 1
	wait := TriggerPollEvery << min(failures, 5)
	if wait > maxPollBackoff {
		wait = maxPollBackoff
	}
	message = strings.TrimSpace(message)
	if len(message) > 300 {
		message = message[:300]
	}
	if err := store.SaveTriggerLook(ctx, tx, t.ID, store.TriggerLook{
		Pending: t.Pending, PollError: message, PollFailures: failures, NextPollAt: now.Add(wait)}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ---- webhook ----

// WebhookFire is a verified webhook request's content.
type WebhookFire struct {
	// Versions maps a group id to the version to deploy there.
	Versions map[string]string
	// Inputs are values for the job's inputs, as text; they replace the trigger's own.
	Inputs map[string]string
	// Digest identifies the signed request (timestamp and body). It is recorded in
	// the transaction that creates the run, so a request that is accepted is
	// remembered and one that failed before that can be sent again.
	Digest []byte
	// PerMinute is how many requests a trigger accepts in a minute, counted in the
	// same transaction under the trigger's row lock so that concurrent requests
	// cannot get past it.
	PerMinute int
	// At is the time the request arrived, as the API's clock has it.
	At time.Time
}

// ErrWebhookRateLimited and ErrWebhookReplay are the answers of FireWebhook to a
// signed request the trigger will not take.
var (
	ErrWebhookRateLimited = errors.New("the trigger has taken as many requests this minute as it may")
	ErrWebhookReplay      = errors.New("this signed request was already accepted")
)

// FireWebhook starts the run of a webhook trigger whose request has been
// verified. The environment, the services and the job are the trigger's:
// nothing in the request can change them. Every refusal is recorded on the
// trigger and returned as a *TriggerRefusedError.
func (e *Engine) FireWebhook(ctx context.Context, triggerID int64, fire WebhookFire) (store.Run, error) {
	tx, err := e.db.Begin(ctx)
	if err != nil {
		return store.Run{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	now := e.now()
	t, err := store.LockTriggerForUpdate(ctx, tx, triggerID)
	if errors.Is(err, store.ErrNotFound) {
		return store.Run{}, ErrNoSuchTrigger
	}
	if err != nil {
		return store.Run{}, err
	}
	if t.Kind != spec.TriggerWebhook {
		return store.Run{}, ErrNoSuchTrigger
	}
	if t.State != "active" {
		return store.Run{}, &TriggerRefusedError{Reason: "the trigger is " + map[string]string{"off": "switched off", "paused": "paused"}[t.State], Inactive: true}
	}
	arrived := fire.At
	if arrived.IsZero() {
		arrived = now
	}
	if fire.PerMinute > 0 {
		recent, err := store.CountWebhookRequestsSince(ctx, tx, t.ID, arrived.Add(-time.Minute))
		if err != nil {
			return store.Run{}, err
		}
		if recent >= fire.PerMinute {
			return store.Run{}, ErrWebhookRateLimited
		}
	}
	if len(fire.Digest) > 0 {
		fresh, err := store.RecordWebhookSeen(ctx, tx, t.ID, fire.Digest, arrived)
		if err != nil {
			return store.Run{}, err
		}
		if !fresh {
			return store.Run{}, ErrWebhookReplay
		}
	}
	refuse := func(reason string) (store.Run, error) {
		if err := e.recordTriggerFiring(ctx, tx, t, store.TriggerFiring{Outcome: "refused", Reason: reason}, now); err != nil {
			return store.Run{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return store.Run{}, err
		}
		return store.Run{}, &TriggerRefusedError{Reason: reason}
	}
	_, job, inventory, err := loadJob(ctx, tx, t.JobSourceID)
	if err != nil {
		if errors.Is(err, ErrNotRunnable) {
			return refuse("the job cannot run now: " + err.Error())
		}
		return store.Run{}, err
	}
	declared, changed := declaredTrigger(job, t)
	if changed != "" {
		return refuse(changed)
	}
	inputs, err := DecodeInputs(t.Inputs)
	if err != nil {
		return refuse("the saved inputs cannot be read")
	}
	for name, value := range fire.Inputs {
		inputs[name] = value
	}
	runID, err := e.runForTrigger(ctx, tx, t, declared, selectionFor(job, inventory, t.Environment, fire.Versions), encodeInputs(inputs), "webhook", now)
	if err != nil {
		return store.Run{}, err
	}
	var reason string
	if runID == 0 {
		firings, listErr := store.ListTriggerFirings(ctx, tx, t.ID, 1)
		if listErr != nil || len(firings) == 0 {
			return store.Run{}, errors.Join(listErr, errors.New("no firing was recorded"))
		}
		reason = firings[0].Reason
	} else if err := store.SetTriggerLastRun(ctx, tx, t.ID, runID); err != nil {
		return store.Run{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return store.Run{}, err
	}
	if runID == 0 {
		return store.Run{}, &TriggerRefusedError{Reason: reason}
	}
	e.publish(ctx, runID, outcome{runChanged: true, legsQueued: true})
	return store.GetRun(ctx, e.db, runID)
}
