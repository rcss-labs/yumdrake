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

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/schedule"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// dueBatch is how many due schedules one sweep takes. The rest wait for the
// next sweep, two seconds later.
const dueBatch = 50

// NotSchedulableError is returned when a job needs approval in the environment:
// a schedule would start the run with nobody to approve it.
type NotSchedulableError struct{ Environment string }

func (e *NotSchedulableError) Error() string {
	return fmt.Sprintf("This job needs approval in %s, so it cannot be scheduled.", e.Environment)
}

// scheduleSelection is the stored selection: the API's lower-case shape.
type scheduleSelection map[string]struct {
	Version  string            `json:"version"`
	Services map[string]string `json:"services"`
}

// SelectionFromJSON reads a selection in the shape the API takes and a schedule
// stores: {group: {version, services: {service: version override}}}.
func SelectionFromJSON(raw []byte) (Selection, error) {
	var stored scheduleSelection
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, fmt.Errorf("decode selection: %w", err)
	}
	sel := Selection{}
	for group, choice := range stored {
		sel[group] = GroupSelection{Version: choice.Version, Services: choice.Services}
	}
	return sel, nil
}

// CheckSchedulable says whether p could start this run by hand now and whether
// the job allows it to start without approval. It returns the refusal a manual
// run would get (ErrForbidden, *SelectionError, ErrNotRunnable) or a
// *NotSchedulableError. It writes nothing.
func (e *Engine) CheckSchedulable(ctx context.Context, p auth.Principal, jobSourceID int64, envName string, sel Selection) error {
	_, err := e.checkSchedulable(ctx, e.db, p, jobSourceID, envName, sel)
	return err
}

func (e *Engine) checkSchedulable(ctx context.Context, db store.DBTX, p auth.Principal, jobSourceID int64, envName string, sel Selection) (prepared, error) {
	pr, err := e.prepare(ctx, db, p, jobSourceID, envName, sel)
	if err != nil {
		return prepared{}, err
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
	return pr, nil
}

// FireDueSchedules starts the runs of the schedules that are due. In one
// transaction it locks the due rows (a row another orchestrator holds is
// skipped, so a due time fires once however many orchestrators sweep) and, for
// each, records what happened and stores the next time. A schedule whose
// firing fails for a reason that is not a refusal is logged and left due; the
// others still fire.
func (e *Engine) FireDueSchedules(ctx context.Context) error {
	tx, err := e.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("fire due schedules: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	now := e.now()
	due, err := store.ClaimDueSchedules(ctx, tx, now, dueBatch)
	if err != nil {
		return err
	}
	var started []int64
	for _, s := range due {
		runID, err := e.fireInSavepoint(ctx, tx, s, now)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			e.log.Error("could not fire schedule", "schedule_id", s.ID, "error", err.Error())
			continue
		}
		if runID != 0 {
			started = append(started, runID)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("fire due schedules: commit: %w", err)
	}
	for _, id := range started { // only now: nobody may see a run that was rolled back
		e.publish(ctx, id, outcome{runChanged: true, legsQueued: true})
	}
	return nil
}

// fireInSavepoint fires one schedule so that a failure undoes only that
// schedule's work.
func (e *Engine) fireInSavepoint(ctx context.Context, tx pgx.Tx, s store.Schedule, now time.Time) (int64, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = sp.Rollback(ctx) }()
	runID, err := e.fire(ctx, sp, s, now)
	if err != nil {
		return 0, err
	}
	if err := sp.Commit(ctx); err != nil {
		return 0, err
	}
	return runID, nil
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
			return 0, err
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

// startScheduledRun creates the run as the owner. A refusal (the owner may not
// run it, a quota, the job changed) comes back as a reason and leaves nothing
// behind; any other error is returned. Everything is done in a savepoint so a
// refusal discards only the run.
func (e *Engine) startScheduledRun(ctx context.Context, tx pgx.Tx, s store.Schedule) (int64, string, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = sp.Rollback(ctx) }()

	// The owner is resolved now: their grants as stored and whether they are
	// disabled. How long ago they last signed in does not matter.
	owner, err := auth.Resolve(ctx, sp, s.OwnerID, "")
	switch {
	case errors.Is(err, auth.ErrDisabled):
		return 0, "the owner is disabled", nil
	case errors.Is(err, store.ErrNotFound):
		return 0, "the owner no longer exists", nil
	case err != nil:
		return 0, "", err
	}
	sel, err := SelectionFromJSON(s.Selection)
	if err != nil {
		return 0, "the saved selection cannot be read", nil //nolint:nilerr // a refusal, not a failure
	}
	pr, err := e.checkSchedulable(ctx, sp, owner, s.JobSourceID, s.Environment, sel)
	if err != nil {
		if isRefusal(err) {
			return 0, refusalReason(err), nil
		}
		return 0, "", err
	}
	created, err := e.createIn(ctx, sp, pr, owner, "schedule", true, nil, &s.ID, s.Name)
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
	return notify.EnqueueScheduleRefused(ctx, tx, notifyChannel(job, notify.KindScheduleRefused), s.Name, reason, now)
}

// isRefusal says whether err is a reason the run may not be created, as
// opposed to a failure of the database.
func isRefusal(err error) bool {
	var selection *SelectionError
	var notSchedulable *NotSchedulableError
	return errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotRunnable) || errors.Is(err, ErrTooManyRuns) ||
		errors.Is(err, store.ErrNotFound) || errors.As(err, &selection) || errors.As(err, &notSchedulable)
}

// refusalReason words a refusal for the schedule's page and the Slack message.
// The refusals are written for the person who asked for a run ("you have…"), so
// they are put in the third person here: the owner is not at the screen.
func refusalReason(err error) string {
	var notSchedulable *NotSchedulableError
	var tooMany *TooManyRunsError
	var selection *SelectionError
	var foreign *ForeignChangeError
	switch {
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
