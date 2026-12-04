package store

import (
	"context"
	"fmt"
	"time"
)

// Schedule says "start this job in this environment with this selection" once
// or every week. The engine fires it as its owner when NextFireAt has passed.
type Schedule struct {
	ID          int64
	Name        string
	JobSourceID int64
	Environment string
	Selection   []byte // JSON, the API's shape: {group: {version, services}}
	// Inputs is a JSON object of the job's inputs to the values the person gave
	// (as text); "{}" for none. They are checked again at each firing.
	Inputs      []byte
	Kind        string // "once" | "weekly"
	Weekdays    []int  // 0 = Sunday .. 6; weekly only
	LocalTime   string // HH:MM in Timezone; weekly only
	OnceAt      *time.Time
	Timezone    string
	State       string // "active" | "paused" | "done"
	PauseReason string
	OwnerID     int64
	// NextFireAt is nil when nothing is left to fire.
	NextFireAt *time.Time
	LastRunID  *int64
	CreatedAt  time.Time
	UpdatedAt  time.Time

	// Filled by Get and List only.
	OwnerName  string
	JobID      string // the job's id as its file declares it; empty before a good read
	JobTitle   string
	LastFiring *ScheduleFiring
}

// ScheduleFiring is what one due time did.
type ScheduleFiring struct {
	ID         int64
	ScheduleID int64
	DueAt      time.Time
	FiredAt    time.Time
	Outcome    string // "created" | "refused" | "missed" | "skipped"
	Reason     string
	RunID      *int64
}

// ScheduleFilter selects schedules for ListSchedules. Zero fields mean "any".
type ScheduleFilter struct {
	JobSourceID int64
	Environment string
	OwnerID     int64
	State       string
}

const scheduleColumns = `s.id, s.name, s.job_source_id, s.environment, s.selection, s.kind, s.weekdays, s.local_time,
	s.once_at, s.timezone, s.state, s.pause_reason, s.owner_id, s.next_fire_at, s.last_run_id, s.created_at, s.updated_at, s.inputs`

// scheduleViewColumns adds the joined, read-only fields.
const scheduleViewColumns = scheduleColumns + `, u.name, j.job_id, j.title,
	lf.id, lf.schedule_id, lf.due_at, lf.fired_at, lf.outcome, lf.reason, lf.run_id`

const scheduleViewFrom = ` FROM schedules s
	JOIN users u ON u.id = s.owner_id
	JOIN job_sources j ON j.id = s.job_source_id
	LEFT JOIN LATERAL (SELECT * FROM schedule_firings f WHERE f.schedule_id = s.id
		ORDER BY f.fired_at DESC, f.id DESC LIMIT 1) lf ON true`

func scanScheduleBase(r rowScanner, extra ...any) (Schedule, error) {
	var s Schedule
	var weekdays []int16
	dest := append([]any{&s.ID, &s.Name, &s.JobSourceID, &s.Environment, &s.Selection, &s.Kind, &weekdays, &s.LocalTime,
		&s.OnceAt, &s.Timezone, &s.State, &s.PauseReason, &s.OwnerID, &s.NextFireAt, &s.LastRunID, &s.CreatedAt, &s.UpdatedAt, &s.Inputs}, extra...)
	if err := r.Scan(dest...); err != nil {
		return Schedule{}, err
	}
	s.Weekdays = make([]int, len(weekdays))
	for i, d := range weekdays {
		s.Weekdays[i] = int(d)
	}
	return s, nil
}

func scanScheduleView(r rowScanner) (Schedule, error) {
	var ownerName, jobID, title string
	var fID, fSchedule *int64
	var fDue, fFired *time.Time
	var fOutcome, fReason *string
	var fRun *int64
	s, err := scanScheduleBase(r, &ownerName, &jobID, &title, &fID, &fSchedule, &fDue, &fFired, &fOutcome, &fReason, &fRun)
	if err != nil {
		return Schedule{}, err
	}
	s.OwnerName, s.JobID, s.JobTitle = ownerName, jobID, title
	if fID != nil {
		s.LastFiring = &ScheduleFiring{ID: *fID, ScheduleID: *fSchedule, DueAt: *fDue, FiredAt: *fFired, Outcome: *fOutcome, Reason: *fReason, RunID: fRun}
	}
	return s, nil
}

// inputsForDB makes an unset inputs object the empty one.
func inputsForDB(inputs []byte) []byte {
	if len(inputs) == 0 {
		return []byte("{}")
	}
	return inputs
}

func weekdaysForDB(days []int) []int16 {
	out := make([]int16, len(days))
	for i, d := range days {
		out[i] = int16(d) //nolint:gosec // a weekday is 0 to 6; the CHECK refuses anything else
	}
	return out
}

// CreateSchedule stores a schedule and returns it as Get would. ErrInvalid for
// a value the CHECK constraints refuse (an empty name, a weekly schedule with
// no weekday), ErrInvalidReference for an unknown job source or user.
func CreateSchedule(ctx context.Context, db DBTX, s Schedule) (Schedule, error) {
	var id int64
	err := db.QueryRow(ctx,
		`INSERT INTO schedules (name, job_source_id, environment, selection, kind, weekdays, local_time, once_at,
			timezone, state, pause_reason, owner_id, next_fire_at, inputs)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::jsonb) RETURNING id`,
		s.Name, s.JobSourceID, s.Environment, s.Selection, s.Kind, weekdaysForDB(s.Weekdays), s.LocalTime, dbTimePtr(s.OnceAt),
		s.Timezone, s.State, s.PauseReason, s.OwnerID, dbTimePtr(s.NextFireAt), inputsForDB(s.Inputs)).Scan(&id)
	if err != nil {
		return Schedule{}, fmt.Errorf("create schedule: %w", mapError(err))
	}
	return GetSchedule(ctx, db, id)
}

// GetSchedule returns the schedule with its owner's name, its job and its last
// firing, or ErrNotFound.
func GetSchedule(ctx context.Context, db DBTX, id int64) (Schedule, error) {
	s, err := scanScheduleView(db.QueryRow(ctx, "SELECT "+scheduleViewColumns+scheduleViewFrom+" WHERE s.id = $1", id))
	if err != nil {
		return Schedule{}, fmt.Errorf("get schedule: %w", mapError(err))
	}
	return s, nil
}

// LockScheduleForUpdate returns the schedule as Get would, holding its row
// locked until the transaction ends, so that what the caller decides from it
// (its state, its owner) cannot be changed by another request before it
// writes. ErrNotFound for an unknown id.
func LockScheduleForUpdate(ctx context.Context, tx DBTX, id int64) (Schedule, error) {
	s, err := scanScheduleView(tx.QueryRow(ctx, "SELECT "+scheduleViewColumns+scheduleViewFrom+" WHERE s.id = $1 FOR UPDATE OF s", id))
	if err != nil {
		return Schedule{}, fmt.Errorf("lock schedule: %w", mapError(err))
	}
	return s, nil
}

// ListSchedules returns the schedules that match the filter, by id. The slice
// is never nil.
func ListSchedules(ctx context.Context, db DBTX, f ScheduleFilter) ([]Schedule, error) {
	rows, err := db.Query(ctx,
		`SELECT `+scheduleViewColumns+scheduleViewFrom+`
		 WHERE ($1 = 0 OR s.job_source_id = $1) AND ($2 = '' OR s.environment = $2)
		   AND ($3 = 0 OR s.owner_id = $3) AND ($4 = '' OR s.state = $4)
		 ORDER BY s.id`, f.JobSourceID, f.Environment, f.OwnerID, f.State)
	if err != nil {
		return nil, fmt.Errorf("list schedules: %w", mapError(err))
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		s, err := scanScheduleView(rows)
		if err != nil {
			return nil, fmt.Errorf("list schedules: %w", mapError(err))
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list schedules: %w", mapError(err))
	}
	return out, nil
}

// UpdateSchedule replaces everything an edit may change (name, job,
// environment, selection, timing, owner, state, pause reason, next firing) and
// returns the schedule as Get would. ErrNotFound for an unknown id.
func UpdateSchedule(ctx context.Context, db DBTX, s Schedule) (Schedule, error) {
	tag, err := db.Exec(ctx,
		`UPDATE schedules SET name = $2, job_source_id = $3, environment = $4, selection = $5, kind = $6, weekdays = $7,
			local_time = $8, once_at = $9, timezone = $10, state = $11, pause_reason = $12, owner_id = $13,
			next_fire_at = $14, inputs = $15::jsonb, updated_at = now()
		 WHERE id = $1`,
		s.ID, s.Name, s.JobSourceID, s.Environment, s.Selection, s.Kind, weekdaysForDB(s.Weekdays), s.LocalTime, dbTimePtr(s.OnceAt),
		s.Timezone, s.State, s.PauseReason, s.OwnerID, dbTimePtr(s.NextFireAt), inputsForDB(s.Inputs))
	if err != nil {
		return Schedule{}, fmt.Errorf("update schedule: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return Schedule{}, fmt.Errorf("update schedule: %w", ErrNotFound)
	}
	return GetSchedule(ctx, db, s.ID)
}

// DeleteSchedule removes the schedule and its firings; the runs it created stay
// and lose their link. ErrNotFound for an unknown id.
func DeleteSchedule(ctx context.Context, db DBTX, id int64) error {
	tag, err := db.Exec(ctx, "DELETE FROM schedules WHERE id = $1", id)
	if err != nil {
		return fmt.Errorf("delete schedule: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delete schedule: %w", ErrNotFound)
	}
	return nil
}

// SetScheduleState changes only the state and the pause reason. ErrNotFound for
// an unknown id.
func SetScheduleState(ctx context.Context, db DBTX, id int64, state, pauseReason string) error {
	tag, err := db.Exec(ctx,
		"UPDATE schedules SET state = $2, pause_reason = $3, updated_at = now() WHERE id = $1", id, state, pauseReason)
	if err != nil {
		return fmt.Errorf("set schedule state: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set schedule state: %w", ErrNotFound)
	}
	return nil
}

// CountSchedulesOwnedBy counts the schedules of every state the user owns.
func CountSchedulesOwnedBy(ctx context.Context, db DBTX, userID int64) (int, error) {
	var n int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM schedules WHERE owner_id = $1", userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count schedules: %w", mapError(err))
	}
	return n, nil
}

// schedulesOfOwnerLockClass is the advisory-lock class that serialises the
// creation of schedules for one owner; like the open-run classes it takes two
// int4 values, so it cannot collide with the single-bigint keys.
const schedulesOfOwnerLockClass int32 = 0x79755343 // "yuSC"

// LockAndCountSchedulesOwnedBy takes a transaction-scoped advisory lock for the
// owner and then counts the schedules they own, so that the count and the
// insert that follows cannot interleave with another save for the same owner.
// Call it in the transaction that writes the schedule.
func LockAndCountSchedulesOwnedBy(ctx context.Context, tx DBTX, userID int64) (int, error) {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1, $2)", schedulesOfOwnerLockClass, int32(userID)); err != nil { //nolint:gosec // only a hash key
		return 0, fmt.Errorf("lock schedules of owner: %w", err)
	}
	return CountSchedulesOwnedBy(ctx, tx, userID)
}

// PauseSchedulesOwnedBy pauses the user's active schedules with the reason and
// returns their ids (never nil). Paused and done schedules are left as they are.
func PauseSchedulesOwnedBy(ctx context.Context, db DBTX, userID int64, reason string) ([]int64, error) {
	rows, err := db.Query(ctx,
		`UPDATE schedules SET state = 'paused', pause_reason = $2, updated_at = now()
		 WHERE owner_id = $1 AND state = 'active' RETURNING id`, userID, reason)
	if err != nil {
		return nil, fmt.Errorf("pause schedules: %w", mapError(err))
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("pause schedules: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ClaimDueSchedules locks and returns up to limit active schedules whose next
// firing time is at or before now, oldest first. A row another transaction has
// locked is skipped, so two orchestrators never take the same one. The locks
// last until the transaction ends; call it in one.
func ClaimDueSchedules(ctx context.Context, tx DBTX, now time.Time, limit int) ([]Schedule, error) {
	return ClaimDueSchedulesExcept(ctx, tx, now, limit, nil)
}

// ClaimDueSchedulesExcept is ClaimDueSchedules leaving out the given ids, for a
// sweep that fires one schedule per transaction and must not come back to one
// it could not finish.
func ClaimDueSchedulesExcept(ctx context.Context, tx DBTX, now time.Time, limit int, except []int64) ([]Schedule, error) {
	if except == nil {
		except = []int64{}
	}
	rows, err := tx.Query(ctx,
		`SELECT `+scheduleColumns+` FROM schedules s
		 WHERE s.state = 'active' AND s.next_fire_at <= $1 AND NOT (s.id = ANY($3))
		 ORDER BY s.next_fire_at, s.id LIMIT $2
		 FOR UPDATE OF s SKIP LOCKED`, dbTime(now), limit, except)
	if err != nil {
		return nil, fmt.Errorf("claim due schedules: %w", mapError(err))
	}
	defer rows.Close()
	out := []Schedule{}
	for rows.Next() {
		s, err := scanScheduleBase(rows)
		if err != nil {
			return nil, fmt.Errorf("claim due schedules: %w", mapError(err))
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim due schedules: %w", mapError(err))
	}
	return out, nil
}

// RecordFiring stores what a due time did. ErrInvalid for an unknown outcome.
func RecordFiring(ctx context.Context, db DBTX, f ScheduleFiring) error {
	_, err := db.Exec(ctx,
		`INSERT INTO schedule_firings (schedule_id, due_at, fired_at, outcome, reason, run_id)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		f.ScheduleID, dbTime(f.DueAt), dbTime(f.FiredAt), f.Outcome, f.Reason, f.RunID)
	if err != nil {
		return fmt.Errorf("record schedule firing: %w", mapError(err))
	}
	return nil
}

// SetNextFire stores the next firing time (nil when none is left) and the state
// after a firing. A non-nil lastRunID replaces the last run; nil keeps it.
func SetNextFire(ctx context.Context, db DBTX, id int64, next *time.Time, state string, lastRunID *int64) error {
	tag, err := db.Exec(ctx,
		`UPDATE schedules SET next_fire_at = $2, state = $3, last_run_id = coalesce($4, last_run_id), updated_at = now()
		 WHERE id = $1`, id, dbTimePtr(next), state, lastRunID)
	if err != nil {
		return fmt.Errorf("set next fire: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set next fire: %w", ErrNotFound)
	}
	return nil
}

// ListFirings returns the newest firings of a schedule first (never nil). A
// limit below 1 means 50; at most 500.
func ListFirings(ctx context.Context, db DBTX, scheduleID int64, limit int) ([]ScheduleFiring, error) {
	if limit < 1 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := db.Query(ctx,
		`SELECT id, schedule_id, due_at, fired_at, outcome, reason, run_id FROM schedule_firings
		 WHERE schedule_id = $1 ORDER BY fired_at DESC, id DESC LIMIT $2`, scheduleID, limit)
	if err != nil {
		return nil, fmt.Errorf("list firings: %w", mapError(err))
	}
	defer rows.Close()
	out := []ScheduleFiring{}
	for rows.Next() {
		var f ScheduleFiring
		if err := rows.Scan(&f.ID, &f.ScheduleID, &f.DueAt, &f.FiredAt, &f.Outcome, &f.Reason, &f.RunID); err != nil {
			return nil, fmt.Errorf("list firings: %w", mapError(err))
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
