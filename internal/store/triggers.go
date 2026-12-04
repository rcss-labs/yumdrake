package store

import (
	"context"
	"fmt"
	"time"
)

// Trigger is a trigger of a job's YAML that a person has switched on (or that
// was switched on and has been switched off since). The job's definition holds
// what it does; this row holds who owns it and what it has done.
type Trigger struct {
	ID          int64
	JobSourceID int64
	Name        string
	Kind        string // "new-version" | "webhook"
	State       string // "off" | "active" | "paused"
	PauseReason string
	// OffReason says in words why a trigger that was switched on is off now.
	OffReason string
	// Definition is the fingerprint (spec.Trigger.Definition) the owner switched on.
	Definition  string
	Environment string
	// Inputs is a JSON object of the final values of the job's inputs.
	Inputs  []byte
	OwnerID int64
	// LastRunID is the run the trigger started last.
	LastRunID *int64
	// Baseline is a JSON list of the versions seen at the last look; nil until the first look.
	Baseline     []byte
	Pending      string
	NextPollAt   *time.Time
	PollError    string
	PollFailures int
	SwitchedOnAt *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time

	// Filled by Get and List only.
	OwnerName  string
	LastFiring *TriggerFiring
}

// TriggerFiring is what one firing of a trigger did.
type TriggerFiring struct {
	ID        int64
	TriggerID int64
	FiredAt   time.Time
	Outcome   string // "created" | "refused" | "skipped"
	Reason    string
	// Detail says what started it: the version, or the request's run.
	Detail string
	RunID  *int64
}

const triggerColumns = `t.id, t.job_source_id, t.name, t.kind, t.state, t.pause_reason, t.off_reason, t.definition, t.environment,
	t.inputs, t.owner_id, t.last_run_id, t.baseline, t.pending, t.next_poll_at, t.poll_error, t.poll_failures,
	t.switched_on_at, t.created_at, t.updated_at`

const triggerViewColumns = triggerColumns + `, u.name,
	lf.id, lf.trigger_id, lf.fired_at, lf.outcome, lf.reason, lf.detail, lf.run_id`

const triggerViewFrom = ` FROM triggers t
	JOIN users u ON u.id = t.owner_id
	LEFT JOIN LATERAL (SELECT * FROM trigger_firings f WHERE f.trigger_id = t.id
		ORDER BY f.fired_at DESC, f.id DESC LIMIT 1) lf ON true`

func scanTriggerBase(r rowScanner, extra ...any) (Trigger, error) {
	var t Trigger
	dest := append([]any{&t.ID, &t.JobSourceID, &t.Name, &t.Kind, &t.State, &t.PauseReason, &t.OffReason, &t.Definition, &t.Environment,
		&t.Inputs, &t.OwnerID, &t.LastRunID, &t.Baseline, &t.Pending, &t.NextPollAt, &t.PollError, &t.PollFailures,
		&t.SwitchedOnAt, &t.CreatedAt, &t.UpdatedAt}, extra...)
	err := r.Scan(dest...)
	return t, err
}

func scanTriggerView(r rowScanner) (Trigger, error) {
	var ownerName string
	var fID, fTrigger, fRun *int64
	var fAt *time.Time
	var fOutcome, fReason, fDetail *string
	t, err := scanTriggerBase(r, &ownerName, &fID, &fTrigger, &fAt, &fOutcome, &fReason, &fDetail, &fRun)
	if err != nil {
		return Trigger{}, err
	}
	t.OwnerName = ownerName
	if fID != nil {
		t.LastFiring = &TriggerFiring{ID: *fID, TriggerID: *fTrigger, FiredAt: *fAt, Outcome: *fOutcome, Reason: *fReason, Detail: *fDetail, RunID: fRun}
	}
	return t, nil
}

// SwitchOnTrigger makes the trigger of the job active, owned by t.OwnerID and
// holding the definition the owner saw. A trigger switched on before is
// replaced, whatever its state: the baseline and the waiting version are
// forgotten, so switching on starts nothing. A new-version trigger is looked at
// at once to record what exists: the caller that has already listed the
// versions passes them as t.Baseline, so what existed at the switch-on is
// recorded in the same statement; with a nil baseline the first sweep takes
// that look instead. It returns the trigger as Get would.
func SwitchOnTrigger(ctx context.Context, db DBTX, t Trigger, now time.Time) (Trigger, error) {
	var next *time.Time
	if t.Kind == "new-version" {
		n := dbTime(now)
		next = &n
	}
	var id int64
	err := db.QueryRow(ctx,
		`INSERT INTO triggers (job_source_id, name, kind, state, definition, environment, inputs, owner_id, next_poll_at, switched_on_at, baseline)
		 VALUES ($1, $2, $3, 'active', $4, $5, $6::jsonb, $7, $8, $9, $10::jsonb)
		 ON CONFLICT (job_source_id, name) DO UPDATE SET
			kind = EXCLUDED.kind, state = 'active', pause_reason = '', off_reason = '', definition = EXCLUDED.definition,
			environment = EXCLUDED.environment, inputs = EXCLUDED.inputs, owner_id = EXCLUDED.owner_id,
			baseline = EXCLUDED.baseline, pending = '', next_poll_at = EXCLUDED.next_poll_at, poll_error = '', poll_failures = 0,
			switched_on_at = EXCLUDED.switched_on_at, updated_at = now()
		 RETURNING id`,
		t.JobSourceID, t.Name, t.Kind, t.Definition, t.Environment, inputsForDB(t.Inputs), t.OwnerID, next, dbTime(now), t.Baseline).Scan(&id)
	if err != nil {
		return Trigger{}, fmt.Errorf("switch on trigger: %w", mapError(err))
	}
	return GetTrigger(ctx, db, id)
}

// GetTrigger returns the trigger with its owner's name and last firing, or ErrNotFound.
func GetTrigger(ctx context.Context, db DBTX, id int64) (Trigger, error) {
	t, err := scanTriggerView(db.QueryRow(ctx, "SELECT "+triggerViewColumns+triggerViewFrom+" WHERE t.id = $1", id))
	if err != nil {
		return Trigger{}, fmt.Errorf("get trigger: %w", mapError(err))
	}
	return t, nil
}

// LockTriggerForUpdate is GetTrigger holding the row locked until the transaction ends.
func LockTriggerForUpdate(ctx context.Context, tx DBTX, id int64) (Trigger, error) {
	t, err := scanTriggerView(tx.QueryRow(ctx, "SELECT "+triggerViewColumns+triggerViewFrom+" WHERE t.id = $1 FOR UPDATE OF t", id))
	if err != nil {
		return Trigger{}, fmt.Errorf("lock trigger: %w", mapError(err))
	}
	return t, nil
}

// ListTriggers returns the triggers of a job source (every job when 0), by id. Never nil.
func ListTriggers(ctx context.Context, db DBTX, jobSourceID int64) ([]Trigger, error) {
	rows, err := db.Query(ctx, "SELECT "+triggerViewColumns+triggerViewFrom+" WHERE ($1 = 0 OR t.job_source_id = $1) ORDER BY t.id", jobSourceID)
	if err != nil {
		return nil, fmt.Errorf("list triggers: %w", mapError(err))
	}
	defer rows.Close()
	out := []Trigger{}
	for rows.Next() {
		t, err := scanTriggerView(rows)
		if err != nil {
			return nil, fmt.Errorf("list triggers: %w", mapError(err))
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SetTriggerState changes the state, the pause reason and the reason it is off.
func SetTriggerState(ctx context.Context, db DBTX, id int64, state, pauseReason, offReason string) error {
	tag, err := db.Exec(ctx,
		`UPDATE triggers SET state = $2, pause_reason = $3, off_reason = $4, updated_at = now() WHERE id = $1`, id, state, pauseReason, offReason)
	if err != nil {
		return fmt.Errorf("set trigger state: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set trigger state: %w", ErrNotFound)
	}
	return nil
}

// ResumeTrigger makes a paused trigger active again. A new-version trigger
// forgets what it had seen while paused (the next look records it and starts
// nothing), so resuming never starts a run for what appeared in the meantime.
// The caller that has already listed the versions passes them as baseline, so
// the first look is made inside the call; with a nil baseline the next sweep takes it.
func ResumeTrigger(ctx context.Context, db DBTX, id int64, now time.Time, baseline []byte) error {
	tag, err := db.Exec(ctx,
		`UPDATE triggers SET state = 'active', pause_reason = '', baseline = $3::jsonb, pending = '',
			next_poll_at = CASE WHEN kind = 'new-version' THEN $2::timestamptz END, poll_error = '', poll_failures = 0, updated_at = now()
		 WHERE id = $1`, id, dbTime(now), baseline)
	if err != nil {
		return fmt.Errorf("resume trigger: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("resume trigger: %w", ErrNotFound)
	}
	return nil
}

// DeleteTrigger removes a trigger row and its firings; its runs stay.
func DeleteTrigger(ctx context.Context, db DBTX, id int64) error {
	_, err := db.Exec(ctx, "DELETE FROM triggers WHERE id = $1", id)
	if err != nil {
		return fmt.Errorf("delete trigger: %w", mapError(err))
	}
	return nil
}

// PauseTriggersOwnedBy pauses the user's active triggers and returns their ids (never nil).
func PauseTriggersOwnedBy(ctx context.Context, db DBTX, userID int64, reason string) ([]int64, error) {
	rows, err := db.Query(ctx,
		`UPDATE triggers SET state = 'paused', pause_reason = $2, updated_at = now()
		 WHERE owner_id = $1 AND state = 'active' RETURNING id`, userID, reason)
	if err != nil {
		return nil, fmt.Errorf("pause triggers: %w", mapError(err))
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("pause triggers: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// TriggerDefinition is what a job's YAML says about one trigger, for ReconcileTriggers.
type TriggerDefinition struct {
	Name, Kind, Environment, Fingerprint string
}

// SwitchedOff is a trigger ReconcileTriggers switched off or removed.
type SwitchedOff struct {
	ID      int64
	Name    string
	Reason  string
	Removed bool
}

// ReconcileTriggers compares the rows of a job with its new definition: a
// trigger that is no longer declared is deleted, and one whose fingerprint
// differs (or whose kind changed) and is not already off is switched off, with
// the reason, so that no one's authority carries over to a trigger they did
// not read. Call it in the transaction that saves the definition.
func ReconcileTriggers(ctx context.Context, tx DBTX, jobSourceID int64, declared []TriggerDefinition) ([]SwitchedOff, error) {
	rows, err := tx.Query(ctx, "SELECT id, name, kind, state, definition, environment FROM triggers WHERE job_source_id = $1 FOR UPDATE", jobSourceID)
	if err != nil {
		return nil, fmt.Errorf("reconcile triggers: %w", mapError(err))
	}
	type row struct {
		id                                         int64
		name, kind, state, definition, environment string
	}
	var existing []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.name, &r.kind, &r.state, &r.definition, &r.environment); err != nil {
			rows.Close()
			return nil, fmt.Errorf("reconcile triggers: %w", err)
		}
		existing = append(existing, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reconcile triggers: %w", err)
	}
	byName := make(map[string]TriggerDefinition, len(declared))
	for _, d := range declared {
		byName[d.Name] = d
	}
	var changed []SwitchedOff
	for _, r := range existing {
		d, ok := byName[r.name]
		switch {
		case !ok:
			if err := DeleteTrigger(ctx, tx, r.id); err != nil {
				return nil, err
			}
			changed = append(changed, SwitchedOff{ID: r.id, Name: r.name, Reason: "the trigger is no longer in the job's file", Removed: true})
		case r.state != "off" && (d.Fingerprint != r.definition || d.Kind != r.kind):
			const reason = "the trigger's definition changed in the job's file; switch it on again to accept the change"
			if _, err := tx.Exec(ctx,
				`UPDATE triggers SET state = 'off', pause_reason = '', off_reason = $2, pending = '', baseline = NULL,
					next_poll_at = NULL, updated_at = now() WHERE id = $1`, r.id, reason); err != nil {
				return nil, fmt.Errorf("reconcile triggers: %w", mapError(err))
			}
			changed = append(changed, SwitchedOff{ID: r.id, Name: r.name, Reason: reason})
		}
	}
	return changed, nil
}

// RecordTriggerFiring stores what a firing did. ErrInvalid for an unknown outcome.
func RecordTriggerFiring(ctx context.Context, db DBTX, f TriggerFiring) error {
	_, err := db.Exec(ctx,
		`INSERT INTO trigger_firings (trigger_id, fired_at, outcome, reason, detail, run_id) VALUES ($1, $2, $3, $4, $5, $6)`,
		f.TriggerID, dbTime(f.FiredAt), f.Outcome, f.Reason, f.Detail, f.RunID)
	if err != nil {
		return fmt.Errorf("record trigger firing: %w", mapError(err))
	}
	return nil
}

// ListTriggerFirings returns the newest firings of a trigger first (never nil), at most limit (1 to 500).
func ListTriggerFirings(ctx context.Context, db DBTX, triggerID int64, limit int) ([]TriggerFiring, error) {
	if limit < 1 || limit > 500 {
		limit = 20
	}
	rows, err := db.Query(ctx,
		`SELECT id, trigger_id, fired_at, outcome, reason, detail, run_id FROM trigger_firings
		 WHERE trigger_id = $1 ORDER BY fired_at DESC, id DESC LIMIT $2`, triggerID, limit)
	if err != nil {
		return nil, fmt.Errorf("list trigger firings: %w", mapError(err))
	}
	defer rows.Close()
	out := []TriggerFiring{}
	for rows.Next() {
		var f TriggerFiring
		if err := rows.Scan(&f.ID, &f.TriggerID, &f.FiredAt, &f.Outcome, &f.Reason, &f.Detail, &f.RunID); err != nil {
			return nil, fmt.Errorf("list trigger firings: %w", mapError(err))
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// PruneTriggerFirings keeps the newest keep firings of every trigger.
func PruneTriggerFirings(ctx context.Context, db DBTX, keep int) error {
	_, err := db.Exec(ctx,
		`DELETE FROM trigger_firings WHERE id IN (
			SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY trigger_id ORDER BY fired_at DESC, id DESC) AS n
				FROM trigger_firings) ranked WHERE n > $1)`, keep)
	if err != nil {
		return fmt.Errorf("prune trigger firings: %w", mapError(err))
	}
	return nil
}

// ClaimDueTriggers takes up to limit active new-version triggers that are due
// and moves their next look forward by lease, in one statement, so that two
// orchestrators never look at the same trigger in the same round: the second
// finds its next look in the future. A row another transaction holds is skipped.
func ClaimDueTriggers(ctx context.Context, db DBTX, now time.Time, limit int, lease time.Duration) ([]Trigger, error) {
	rows, err := db.Query(ctx,
		`WITH due AS (
			SELECT id FROM triggers WHERE state = 'active' AND kind = 'new-version' AND next_poll_at <= $1
			ORDER BY next_poll_at, id LIMIT $2 FOR UPDATE SKIP LOCKED)
		 UPDATE triggers t SET next_poll_at = $3 FROM due WHERE t.id = due.id
		 RETURNING `+triggerColumns, dbTime(now), limit, dbTime(now.Add(lease)))
	if err != nil {
		return nil, fmt.Errorf("claim due triggers: %w", mapError(err))
	}
	defer rows.Close()
	out := []Trigger{}
	for rows.Next() {
		t, err := scanTriggerBase(rows)
		if err != nil {
			return nil, fmt.Errorf("claim due triggers: %w", mapError(err))
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TriggerLook is what a look at a new-version trigger's versions leaves behind.
type TriggerLook struct {
	// Baseline is the JSON list of versions now known (nil leaves it as it is).
	Baseline []byte
	Pending  string
	// PollError is "" for a look that worked.
	PollError    string
	PollFailures int
	NextPollAt   time.Time
	// LastRunID, when non-nil, replaces the trigger's last run.
	LastRunID *int64
}

// SaveTriggerLook stores the result of a look.
func SaveTriggerLook(ctx context.Context, db DBTX, id int64, look TriggerLook) error {
	tag, err := db.Exec(ctx,
		`UPDATE triggers SET baseline = coalesce($2::jsonb, baseline), pending = $3, poll_error = $4, poll_failures = $5,
			next_poll_at = $6, last_run_id = coalesce($7, last_run_id), updated_at = now() WHERE id = $1`,
		id, look.Baseline, look.Pending, look.PollError, look.PollFailures, dbTime(look.NextPollAt), look.LastRunID)
	if err != nil {
		return fmt.Errorf("save trigger look: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("save trigger look: %w", ErrNotFound)
	}
	return nil
}

// SetTriggerLastRun records the run a webhook trigger started last.
func SetTriggerLastRun(ctx context.Context, db DBTX, id, runID int64) error {
	_, err := db.Exec(ctx, "UPDATE triggers SET last_run_id = $2, updated_at = now() WHERE id = $1", id, runID)
	if err != nil {
		return fmt.Errorf("set trigger last run: %w", mapError(err))
	}
	return nil
}

// RecordWebhookSeen remembers a request's digest; it reports false when the
// same digest was already accepted for the trigger (a replay).
func RecordWebhookSeen(ctx context.Context, db DBTX, triggerID int64, digest []byte, now time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`INSERT INTO trigger_webhook_seen (trigger_id, digest, seen_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
		triggerID, digest, dbTime(now))
	if err != nil {
		return false, fmt.Errorf("record webhook seen: %w", mapError(err))
	}
	return tag.RowsAffected() == 1, nil
}

// PruneWebhookSeen forgets the digests older than before.
func PruneWebhookSeen(ctx context.Context, db DBTX, before time.Time) error {
	_, err := db.Exec(ctx, "DELETE FROM trigger_webhook_seen WHERE seen_at < $1", dbTime(before))
	if err != nil {
		return fmt.Errorf("prune webhook seen: %w", mapError(err))
	}
	return nil
}

// CountWebhookRequestsSince counts the requests accepted for the trigger since the time given.
func CountWebhookRequestsSince(ctx context.Context, db DBTX, triggerID int64, since time.Time) (int, error) {
	var n int
	err := db.QueryRow(ctx, "SELECT count(*) FROM trigger_webhook_seen WHERE trigger_id = $1 AND seen_at >= $2", triggerID, dbTime(since)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count webhook requests: %w", mapError(err))
	}
	return n, nil
}
