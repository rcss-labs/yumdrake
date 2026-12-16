package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/schedule"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// dueBatch is how many due schedules one sweep fires. The rest wait for the
// next sweep, two seconds later.
const dueBatch = 50

// NotSchedulableError is returned when a job needs approval in the environment:
// a schedule would start the run with nobody to approve it.
type NotSchedulableError struct {
	Environment string
	// Job names the job the run starts that needs the approval; "" when the job itself does.
	Job string
}

func (e *NotSchedulableError) Error() string {
	if e.Job != "" {
		return fmt.Sprintf("Job %q, which this job starts, needs approval in %s, so it cannot be scheduled.", e.Job, e.Environment)
	}
	return fmt.Sprintf("This job needs approval in %s, so it cannot be scheduled.", e.Environment)
}

// scheduleSelection is the stored selection: the API's lower-case shape.
type scheduleSelection map[string]struct {
	Version      string            `json:"version"`
	ConfigBranch string            `json:"config_branch"`
	Services     map[string]string `json:"services"`
}

// SelectionFromJSON reads a selection in the shape the API takes and a schedule
// stores: {group: {version, config_branch, services: {service: version override}}}.
func SelectionFromJSON(raw []byte) (Selection, error) {
	var stored scheduleSelection
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, fmt.Errorf("decode selection: %w", err)
	}
	sel := Selection{}
	for group, choice := range stored {
		sel[group] = GroupSelection{Version: choice.Version, ConfigBranch: choice.ConfigBranch, Services: choice.Services}
	}
	return sel, nil
}

// CheckSchedulable says whether p could start this run by hand now and whether
// the job allows it to start without approval. It returns the refusal a manual
// run would get (ErrForbidden, *SelectionError, ErrNotRunnable) or a
// *NotSchedulableError. It writes nothing.
func (e *Engine) CheckSchedulable(ctx context.Context, p auth.Principal, jobSourceID int64, envName string, sel Selection) error {
	_, err := e.CheckSchedulableWithInputs(ctx, p, jobSourceID, envName, sel, nil)
	return err
}

// CheckSchedulableWithInputs is CheckSchedulable for a job that asks questions:
// the answers are checked as a run would check them (an *InputsError names the
// problems). It returns the final values of the inputs (defaults filled in),
// which is what a schedule keeps, as a run does.
func (e *Engine) CheckSchedulableWithInputs(ctx context.Context, p auth.Principal, jobSourceID int64, envName string, sel Selection, inputs map[string]string) (map[string]string, error) {
	pr, err := e.checkSchedulable(ctx, e.db, p, jobSourceID, envName, sel, inputs)
	if err != nil {
		return nil, err
	}
	return pr.inputs, nil
}

func (e *Engine) checkSchedulable(ctx context.Context, db store.DBTX, p auth.Principal, jobSourceID int64, envName string, sel Selection, inputs map[string]string) (prepared, error) {
	// Not checked against requires: the answer changes by the hour, so each firing asks.
	return e.checkAutomatic(ctx, db, p, jobSourceID, envName, sel, inputs, false, false)
}

// checkAutomatic is what a run that starts without its owner at the screen
// (a schedule's, a trigger's) must pass: everything a person's run passes, and
// approval only where the caller allows the run to wait for one (a trigger with
// allow_approval): otherwise a job that needs approval is refused.
func (e *Engine) checkAutomatic(ctx context.Context, db store.DBTX, p auth.Principal, jobSourceID int64, envName string, sel Selection, inputs map[string]string, allowApproval, requires bool) (prepared, error) {
	pr, err := e.prepareRun(ctx, db, p, jobSourceID, envName, sel, inputs, requires, nil)
	if err != nil {
		return prepared{}, err
	}
	if allowApproval {
		return pr, nil
	}
	if needsApproval(pr.job, pr.environment.Label) {
		return prepared{}, &NotSchedulableError{Environment: envName}
	}
	if required := ForeignApprovalEnvironments(pr.job, pr.foreign); len(required) > 0 {
		accounts := make([]string, 0, len(required))
		for account := range required {
			accounts = append(accounts, account)
		}
		sort.Strings(accounts)
		return prepared{}, &NotSchedulableError{Environment: required[accounts[0]][0].Name}
	}
	for _, member := range Descendants(pr.tree) {
		if member.ApprovalNeeds {
			return prepared{}, &NotSchedulableError{Environment: envName, Job: member.Job}
		}
	}
	return pr, nil
}

// FireDueSchedules starts the runs of the schedules that are due, at most
// dueBatch per call. Each one is fired in a short transaction of its own, so
// no owner or environment lock is held while other schedules are worked on: it
// claims one due row (a row another orchestrator holds is skipped, so a due
// time fires once however many orchestrators sweep), fires it, records what
// happened, stores the next time and commits. A firing that fails inside the
// system is recorded as a refusal that points at the log; only a failure to
// write that record leaves the schedule due, and the sweep goes on without it.
func (e *Engine) FireDueSchedules(ctx context.Context) error {
	var failed []int64
	for fired := 0; fired < dueBatch; fired++ {
		id, more, err := e.fireNextDue(ctx, failed)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if id == 0 { // nothing was claimed, so there is nothing to skip: the database refuses us
				return err
			}
			e.log.Error("could not fire schedule", "schedule_id", id, "error", err.Error())
			failed = append(failed, id)
			continue
		}
		if !more {
			return nil
		}
	}
	return nil
}

// fireNextDue claims, fires and commits one due schedule other than those in
// except. more is false when none was due. On an error id is the schedule that
// could not be finished (0 when none was claimed).
func (e *Engine) fireNextDue(ctx context.Context, except []int64) (id int64, more bool, err error) {
	tx, err := e.db.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("fire due schedules: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	now := e.now()
	due, err := store.ClaimDueSchedulesExcept(ctx, tx, now, 1, except)
	if err != nil {
		return 0, false, err
	}
	if len(due) == 0 {
		return 0, false, nil
	}
	s := due[0]
	runID, err := e.fire(ctx, tx, s, now)
	if err != nil {
		return s.ID, true, err
	}
	if err := tx.Commit(ctx); err != nil {
		return s.ID, true, fmt.Errorf("fire due schedules: commit: %w", err)
	}
	if runID != 0 { // only now: nobody may see a run that was rolled back
		e.publish(ctx, runID, outcome{runChanged: true, legsQueued: true})
	}
	return s.ID, true, nil
}

// internalErrorReason is what a firing says when the system failed while
// creating the run; the cause is in the orchestrator log.
const internalErrorReason = "internal error; see the orchestrator log"

// isTransient says whether err is the database or the connection failing for a
// moment (a deadlock, a serialization failure, a lost connection, a shutdown, a lock that could not be had):
// the schedule should be tried again, not refused.
func isTransient(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return strings.HasPrefix(pgErr.Code, "40") || strings.HasPrefix(pgErr.Code, "08") || strings.HasPrefix(pgErr.Code, "57") ||
			pgErr.Code == "55P03" // lock_not_available
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// fire decides what a due time does, records it and stores the next time. It
// returns the id of the run it created, or 0.
func (e *Engine) fire(ctx context.Context, tx pgx.Tx, s store.Schedule, now time.Time) (int64, error) {
	due := *s.NextFireAt
	var (
		outcomeName string
		reason      string
		runID       int64
	)
	switch {
	case now.Sub(due) > schedule.MissedAfter:
		outcomeName, reason = "missed", fmt.Sprintf("it was due at %s and the orchestrator did not get to it within 10 minutes", due.UTC().Format("2006-01-02 15:04 UTC"))
	default:
		open, err := e.previousRunOpen(ctx, tx, s)
		if err != nil {
			return 0, err
		}
		if open {
			outcomeName, reason = "skipped", "previous run still open"
			break
		}
		id, refusal, err := e.startScheduledRun(ctx, tx, s)
		if err != nil {
			if isTransient(err) || ctx.Err() != nil {
				return 0, err
			}
			// The cause goes to the log once; the schedule's page says only that the system failed.
			e.log.Error("could not create the run of a schedule", "schedule_id", s.ID, "error", err.Error())
			refusal = internalErrorReason
		}
		if refusal != "" {
			outcomeName, reason = "refused", refusal
			break
		}
		outcomeName, runID = "created", id
	}

	firing := store.ScheduleFiring{ScheduleID: s.ID, DueAt: due, FiredAt: now, Outcome: outcomeName, Reason: reason}
	var runRef *int64
	detail := map[string]any{"schedule_id": s.ID, "outcome": outcomeName}
	if runID != 0 {
		firing.RunID, runRef = &runID, &runID
		detail["run_id"] = runID
	} else {
		detail["reason"] = reason
	}
	if err := store.RecordFiring(ctx, tx, firing); err != nil {
		return 0, err
	}
	if err := audit.Record(ctx, tx, nil, now, audit.Event{
		Action: "schedule.fire", TargetType: "schedule", TargetID: fmt.Sprint(s.ID), Detail: detail,
	}); err != nil {
		return 0, err
	}
	if outcomeName == "refused" {
		if err := e.tellScheduleRefused(ctx, tx, s, reason, now); err != nil {
			return 0, err
		}
	}

	timing := timingOf(s)
	next, state := (*time.Time)(nil), "done"
	if s.Kind == schedule.Weekly {
		if at, ok := timing.Next(now); ok {
			next, state = &at, "active"
		} else {
			e.log.Error("schedule has no next time; leaving it paused", "schedule_id", s.ID)
			state = "paused"
		}
	}
	if err := store.SetNextFire(ctx, tx, s.ID, next, state, runRef); err != nil {
		return 0, err
	}
	if state == "paused" {
		if err := store.SetScheduleState(ctx, tx, s.ID, "paused", "its next time cannot be worked out"); err != nil {
			return 0, err
		}
	}
	return runID, nil
}

func timingOf(s store.Schedule) schedule.Timing {
	t := schedule.Timing{Kind: s.Kind, LocalTime: s.LocalTime, Timezone: s.Timezone}
	for _, d := range s.Weekdays {
		t.Weekdays = append(t.Weekdays, time.Weekday(d))
	}
	if s.OnceAt != nil {
		t.OnceAt = *s.OnceAt
	}
	return t
}

// previousRunOpen reports whether the run this schedule last created has not
// reached a final state.
func (e *Engine) previousRunOpen(ctx context.Context, tx pgx.Tx, s store.Schedule) (bool, error) {
	if s.LastRunID == nil {
		return false, nil
	}
	run, err := store.GetRun(ctx, tx, *s.LastRunID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !isFinalRunState(run.State), nil
}

// startScheduledRun creates the run of a schedule as its owner; see startAsOwner.
func (e *Engine) startScheduledRun(ctx context.Context, tx pgx.Tx, s store.Schedule) (int64, string, error) {
	return e.startAsOwner(ctx, tx, ownerRun{
		OwnerID: s.OwnerID, JobSourceID: s.JobSourceID, Environment: s.Environment, Selection: s.Selection, Inputs: s.Inputs,
		Via: "schedule", ScheduleID: &s.ID, Name: s.Name,
	})
}

// ownerRun is a run to create as a person who is not at the screen: the owner
// of a schedule or a trigger.
type ownerRun struct {
	OwnerID     int64
	JobSourceID int64
	Environment string
	Selection   []byte // the API's shape, see SelectionFromJSON
	Inputs      []byte // JSON object of input values
	// AllowApproval lets the run wait for approval instead of being refused.
	AllowApproval bool
	Via           string
	ScheduleID    *int64
	TriggerID     *int64
	// Name is the schedule's or the trigger's name, for the run's first line and audit entry.
	Name string
}

// startAsOwner creates the run as the owner. A refusal (the owner may not
// run it, a quota, the job changed) comes back as a reason and leaves nothing
// behind; any other error is returned. Everything is done in a savepoint so a
// refusal discards only the run.
func (e *Engine) startAsOwner(ctx context.Context, tx pgx.Tx, w ownerRun) (int64, string, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = sp.Rollback(ctx) }()

	// The owner is resolved now: their grants as stored and whether they are
	// disabled. How long ago they last signed in does not matter.
	owner, err := auth.Resolve(ctx, sp, w.OwnerID, "")
	switch {
	case errors.Is(err, auth.ErrDisabled):
		return 0, "the owner is disabled", nil
	case errors.Is(err, store.ErrNotFound):
		return 0, "the owner no longer exists", nil
	case err != nil:
		return 0, "", err
	}
	sel, err := SelectionFromJSON(w.Selection)
	if err != nil {
		return 0, "the saved selection cannot be read", nil //nolint:nilerr // a refusal, not a failure
	}
	inputs, err := DecodeInputs(w.Inputs)
	if err != nil {
		return 0, "the saved inputs cannot be read", nil //nolint:nilerr // a refusal, not a failure
	}
	pr, err := e.checkAutomatic(ctx, sp, owner, w.JobSourceID, w.Environment, sel, inputs, w.AllowApproval, true)
	if err != nil {
		if isRefusal(err) {
			return 0, refusalReason(err), nil
		}
		return 0, "", err
	}
	created, err := e.createIn(ctx, sp, pr, owner, w.Via, true, nil, w.ScheduleID, w.TriggerID, w.Name)
	if err != nil {
		if isRefusal(err) {
			return 0, refusalReason(err), nil
		}
		return 0, "", err
	}
	if err := sp.Commit(ctx); err != nil {
		return 0, "", err
	}
	return created.ID, "", nil
}

// tellScheduleRefused posts a refused firing to the job's Slack channel, when
// the job has one.
func (e *Engine) tellScheduleRefused(ctx context.Context, tx pgx.Tx, s store.Schedule, reason string, now time.Time) error {
	source, err := store.GetJobSource(ctx, tx, s.JobSourceID)
	if errors.Is(err, store.ErrNotFound) {
		return nil // the job is gone; there is no channel to tell
	}
	if err != nil {
		return err
	}
	var job spec.Job
	if len(source.LastGood) == 0 || json.Unmarshal(source.LastGood, &job) != nil {
		return nil
	}
	return notify.EnqueueScheduleRefused(ctx, tx, slackChannelFor(job, notify.KindScheduleRefused, notify.KindScheduleRefused), s.Name, reason, now)
}

// isRefusal says whether err is a reason the run may not be created, as
// opposed to a failure of the database.
func isRefusal(err error) bool {
	var selection *SelectionError
	var inputs *InputsError
	var notSchedulable *NotSchedulableError
	var requires *RequiresError
	return errors.As(err, &requires) || errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotRunnable) || errors.Is(err, ErrTooManyRuns) ||
		errors.Is(err, store.ErrNotFound) || errors.As(err, &selection) || errors.As(err, &inputs) || errors.As(err, &notSchedulable)
}

// refusalReason words a refusal for the schedule's page and the Slack message.
// The refusals are written for the person who asked for a run ("you have…"), so
// they are put in the third person here: the owner is not at the screen.
func refusalReason(err error) string {
	var notSchedulable *NotSchedulableError
	var tooMany *TooManyRunsError
	var selection *SelectionError
	var inputs *InputsError
	var foreign *ForeignChangeError
	var requires *RequiresError
	switch {
	case errors.As(err, &requires):
		return "the job's requires rule is not met: " + requires.Error()
	case errors.As(err, &inputs):
		return "the inputs are no longer valid: " + inputs.Error()
	case errors.As(err, &notSchedulable):
		return notSchedulable.Error()
	case errors.As(err, &tooMany):
		if tooMany.Environment != "" {
			return fmt.Sprintf("%s already has %d open runs (the limit is %d)", tooMany.Environment, tooMany.Open, tooMany.Limit)
		}
		return fmt.Sprintf("the owner already has %d open runs (the limit is %d)", tooMany.Open, tooMany.Limit)
	case errors.As(err, &selection):
		return "the selection is no longer valid: " + selection.Error()
	case errors.As(err, &foreign):
		return "the owner is no longer allowed to run this job's changes in another AWS account"
	case errors.Is(err, ErrForbidden):
		return "the owner is no longer allowed to run this job here"
	case errors.Is(err, ErrNotRunnable):
		msg := err.Error()
		if i := strings.Index(msg, ErrNotRunnable.Error()+": "); i >= 0 {
			msg = msg[i+len(ErrNotRunnable.Error())+2:]
		}
		return "the job cannot run now: " + msg
	case errors.Is(err, store.ErrNotFound):
		return "the job no longer exists"
	}
	return err.Error()
}
