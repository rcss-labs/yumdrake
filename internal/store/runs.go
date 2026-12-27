package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrRunFinal is returned by UpdateRunState when the run is already in a final
// state; nothing was changed.
var ErrRunFinal = errors.New("run is in a final state")

// Run is one deploy or restore of a job. Its state machine lives in the engine
// package; the store only enforces the list of valid values.
type Run struct {
	ID                         int64
	Kind                       string // "deploy" | "restore"
	JobSourceID                int64
	JobID                      string
	JobSnapshot                []byte // JSON spec.Job
	InventoryCommit, JobCommit string
	// InventorySnapshotID is the inventory snapshot the run was planned against.
	InventorySnapshotID int64
	Environment, Label  string
	AWSAccount          string
	FolderID            int64
	Selection           []byte // JSON engine.Selection
	// LockResources are the resources the run locks when it starts.
	LockResources []string
	Manifest      []byte // JSON, nil until resolved
	// SkippedSteps is a JSON list of the steps the run leaves out because their
	// when is false (engine.SkippedStep); "[]" when there are none.
	SkippedSteps []byte
	// Inputs is a JSON object of the job's inputs to their final values as text
	// (engine.Inputs); "{}" when the job has none or the run is a restore.
	Inputs            []byte
	ManifestID        string
	ApprovalRequired  bool
	AutoStart         bool
	State, WaitReason string
	// EndReason says in plain words why the run ended; empty until it is final.
	EndReason   string
	RequestedBy int64
	Via         string // "web" | "cli" | "schedule" | "trigger" | "on_failure" | "run-job"
	ParentRunID *int64
	// ScheduleID is the schedule that started the run (via "schedule"); nil when
	// there is none or the schedule was deleted.
	ScheduleID *int64
	// TriggerID is the trigger that started the run (via "trigger"); nil when
	// there is none or the trigger was deleted.
	TriggerID         *int64
	CancelRequestedBy *int64
	CreatedAt         time.Time
	// StateChangedAt is when the run last went through UpdateRunState (or was
	// inserted). Planned and approval expiry measure from it.
	StateChangedAt                           time.Time
	StartedAt, FinishedAt, CancelRequestedAt *time.Time
	// FailureStepsStartedAt is when the run released the steps of the job's
	// on_failure block; nil until then, and for a run of a job without one.
	FailureStepsStartedAt *time.Time
	// SuccessStepsStartedAt and AlwaysStepsStartedAt are the same for the job's
	// on_success and always blocks.
	SuccessStepsStartedAt, AlwaysStepsStartedAt *time.Time
	// RestoreNote says why the automatic restore of a failed run could not be
	// created ("Could not restore automatically: ..."); empty when there is
	// nothing to say.
	RestoreNote string
	// StartedByRunID and StartedByLegID say which run, and which run-job leg of
	// it, started this run; nil for a run a person, schedule or trigger started.
	StartedByRunID, StartedByLegID *int64
	// Tree is the JSON list of the jobs the run's run-job steps start, planned
	// and pinned when the run was created (engine.PlannedChild); "[]" for none.
	Tree []byte
	// RequiresMet is the JSON list of RequiresMet: per requires entry and
	// service, the run that satisfied it. "[]" for none.
	RequiresMet []byte
}

// RequiresMet says which earlier run satisfied one requires entry of a run,
// for one service at one version (Service and Version are empty for an entry
// with same_version: false). It is pinned in runs.requires_met.
type RequiresMet struct {
	Entry       int       `json:"entry"`
	Job         string    `json:"job"`
	Service     string    `json:"service,omitempty"`
	Version     string    `json:"version,omitempty"`
	RunID       int64     `json:"run_id"`
	Environment string    `json:"environment"`
	FinishedAt  time.Time `json:"finished_at"`
}

// The phases of a run's steps. A step of the on_failure phase is planned with
// the run and its legs are held back until the run has failed.
const (
	PhaseRun       = "run"
	PhaseOnFailure = "on_failure"
	PhaseOnSuccess = "on_success"
	PhaseAlways    = "always"
)

// PhaseStartedAt is when the run released the steps of the phase, nil until it
// did (and always nil for PhaseRun, which is never held back).
func (r Run) PhaseStartedAt(phase string) *time.Time {
	switch phase {
	case PhaseOnFailure:
		return r.FailureStepsStartedAt
	case PhaseOnSuccess:
		return r.SuccessStepsStartedAt
	case PhaseAlways:
		return r.AlwaysStepsStartedAt
	}
	return nil
}

// AnyPhaseStarted says the run released the steps of at least one phase that
// runs after its ordinary steps.
func (r Run) AnyPhaseStarted() bool {
	return r.FailureStepsStartedAt != nil || r.SuccessStepsStartedAt != nil || r.AlwaysStepsStartedAt != nil
}

// RunStep is one step of a run's plan, copied from the job when the run is
// created.
type RunStep struct {
	ID, RunID   int64
	Name, Use   string
	GroupID     string
	Position    int
	MaxParallel int
	Timeout     time.Duration
	Needs       []byte // JSON []spec.Need
	// RetryAttempts is the total number of tries the step may have (0 for a
	// step without retry); RetryWait is the pause before each new try.
	RetryAttempts int
	RetryWait     time.Duration
	// BatchSize is the number of legs of the step per wave (0 for a step
	// without batch); BatchWait is the pause after a wave fully succeeded
	// before the next may start.
	BatchSize int
	BatchWait time.Duration
	// Phase is one of the Phase constants; "" on a step about to be inserted
	// means PhaseRun.
	Phase string
	// AllowFailure says a leg of the step that failed its last try does not
	// fail the run.
	AllowFailure bool
	// ChangedAccounts are the AWS accounts other than the run's own that the
	// step changes; a leg of the step counts against each one's limit. Empty
	// for a step made before the column existed.
	ChangedAccounts []string
}

// RunFilter selects runs for ListRuns. Zero fields mean "any".
type RunFilter struct {
	JobSourceID int64
	Environment string
	States      []string
	// Query matches, case-insensitively as a substring, the job id, label,
	// environment, manifest id or the run id.
	Query    string
	BeforeID int64 // only runs with a smaller id, for paging
	Limit    int   // default 50, at most 500
	// Label matches the run's label exactly; empty for any.
	Label string
	// Service keeps the runs with an ordinary step leg of this service; empty for any.
	Service string
	// Since keeps the runs created at or after it; zero for any.
	Since time.Time
	// Until keeps the runs created before it; zero for any.
	Until time.Time
	// JobSourceIDs, Environments, Labels and RequestedBy each keep the runs matching any of the values; empty
	// for any. They apply together with the single-value fields above.
	JobSourceIDs []int64
	Environments []string
	Labels       []string
	RequestedBy  []int64
	// Sort is one of the RunSort constants; empty is RunSortStarted. Asc reverses the default newest-first direction.
	// Runs without a value for the key (a duration, say) come last in both directions, and
	// ties are broken by id, newest first, so a page boundary is stable.
	Sort string
	Asc  bool
	// Offset skips that many runs; it pages any order other than newest first, where BeforeID is cheaper.
	Offset int
}

// The sort keys of ListRuns.
const (
	RunSortStarted     = "started"
	RunSortRun         = "run"
	RunSortStatus      = "status"
	RunSortJob         = "job"
	RunSortEnvironment = "environment"
	RunSortDuration    = "duration"
	RunSortBy          = "by"
)

// RunSortKeys are the values RunFilter.Sort accepts.
var RunSortKeys = []string{RunSortStarted, RunSortRun, RunSortStatus, RunSortJob, RunSortEnvironment, RunSortDuration, RunSortBy}

// runSortExpressions maps each sort key to a fixed SQL expression; request text never reaches the SQL.
// The status rank puts problems first: failed-like, waiting, running, cancelled-like, succeeded.
var runSortExpressions = map[string]string{
	RunSortStarted: "runs.id",
	RunSortRun:     "runs.id",
	RunSortStatus: `(CASE runs.state
		WHEN 'failed' THEN 0 WHEN 'partially_succeeded' THEN 0 WHEN 'needs_reconciliation' THEN 0
		WHEN 'resolving' THEN 1 WHEN 'planned' THEN 1 WHEN 'waiting_approval' THEN 1 WHEN 'queued' THEN 1
		WHEN 'running' THEN 2
		WHEN 'succeeded' THEN 4
		ELSE 3 END)`,
	RunSortJob:         `lower(coalesce(nullif((SELECT js.title FROM job_sources js WHERE js.id = runs.job_source_id), ''), runs.job_id))`,
	RunSortEnvironment: "lower(runs.environment)",
	RunSortDuration:    "extract(epoch FROM runs.finished_at - runs.started_at)",
	RunSortBy:          `lower((SELECT coalesce(nullif(u.name, ''), u.email) FROM users u WHERE u.id = runs.requested_by))`,
}

// IsDefaultRunOrder says whether the filter lists runs newest first by id, the order BeforeID pages.
func (f RunFilter) IsDefaultRunOrder() bool {
	return (f.Sort == "" || f.Sort == RunSortStarted) && !f.Asc
}

const (
	defaultRunListLimit = 50
	maxRunListLimit     = 500
)

// finalRunStates are the states a run never leaves.
// FinalRunStatesSQL is the SQL list of the states a run cannot leave.
const FinalRunStatesSQL = `('succeeded', 'partially_succeeded', 'failed', 'cancelled', 'rejected', 'expired', 'invalidated')`

const runColumns = `id, kind, job_source_id, job_id, job_snapshot, inventory_commit, job_commit,
	inventory_snapshot_id, environment, label, aws_account, folder_id, selection, lock_resources, manifest, manifest_id,
	approval_required, auto_start, state, wait_reason, end_reason, requested_by, via, parent_run_id, schedule_id, trigger_id,
	cancel_requested_by, cancel_requested_at, created_at, state_changed_at, started_at, finished_at, skipped_steps, inputs,
	failure_steps_started_at, restore_note, success_steps_started_at, always_steps_started_at,
	started_by_run_id, started_by_leg_id, tree, requires_met`

func scanRun(r rowScanner) (Run, error) {
	var x Run
	err := r.Scan(&x.ID, &x.Kind, &x.JobSourceID, &x.JobID, &x.JobSnapshot, &x.InventoryCommit, &x.JobCommit,
		&x.InventorySnapshotID, &x.Environment, &x.Label, &x.AWSAccount, &x.FolderID, &x.Selection, &x.LockResources, &x.Manifest, &x.ManifestID,
		&x.ApprovalRequired, &x.AutoStart, &x.State, &x.WaitReason, &x.EndReason, &x.RequestedBy, &x.Via, &x.ParentRunID, &x.ScheduleID, &x.TriggerID,
		&x.CancelRequestedBy, &x.CancelRequestedAt, &x.CreatedAt, &x.StateChangedAt, &x.StartedAt, &x.FinishedAt, &x.SkippedSteps, &x.Inputs,
		&x.FailureStepsStartedAt, &x.RestoreNote, &x.SuccessStepsStartedAt, &x.AlwaysStepsStartedAt,
		&x.StartedByRunID, &x.StartedByLegID, &x.Tree, &x.RequiresMet)
	return x, err
}

// InsertRun stores a run with its steps and legs in one transaction (a
// savepoint when db is already a transaction), so a failure leaves nothing.
//
// A leg's StepID, when not nil, is an index into steps (the ids do not exist
// yet); the stored leg points at the stored step. A zero r.CreatedAt means
// now; CreatedAt and StateChangedAt both start at that time. ErrInvalid for a
// value the CHECK constraints refuse or a step index out of range,
// ErrInvalidReference for an unknown job source, folder or user.
func InsertRun(ctx context.Context, db DBTX, r Run, steps []RunStep, legs []Leg) (Run, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return Run{}, fmt.Errorf("insert run: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var created any // NULL makes the column default (now()) apply to both times
	if !r.CreatedAt.IsZero() {
		created = dbTime(r.CreatedAt)
	}
	lockResources := r.LockResources
	if lockResources == nil {
		lockResources = []string{} // a nil slice would be written as NULL
	}
	skippedSteps := r.SkippedSteps
	if len(skippedSteps) == 0 {
		skippedSteps = []byte("[]")
	}
	inputs := r.Inputs
	if len(inputs) == 0 {
		inputs = []byte("{}")
	}
	tree := r.Tree
	if len(tree) == 0 {
		tree = []byte("[]")
	}
	requiresMet := r.RequiresMet
	if len(requiresMet) == 0 {
		requiresMet = []byte("[]")
	}
	row := tx.QueryRow(ctx,
		`INSERT INTO runs (kind, job_source_id, job_id, job_snapshot, inventory_commit, job_commit,
			inventory_snapshot_id, environment, label, aws_account, folder_id, selection, lock_resources,
			manifest, manifest_id, approval_required, auto_start, state, wait_reason, requested_by, via,
			parent_run_id, schedule_id, trigger_id, created_at, state_changed_at, skipped_steps, inputs,
			started_by_run_id, started_by_leg_id, tree, requires_met)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20,
			$21, $22, $23, $24, coalesce($25::timestamptz, now()), coalesce($25::timestamptz, now()), $26::jsonb, $27::jsonb,
			$28, $29, $30::jsonb, $31::jsonb)
		 RETURNING `+runColumns,
		r.Kind, r.JobSourceID, r.JobID, r.JobSnapshot, r.InventoryCommit, r.JobCommit,
		r.InventorySnapshotID, r.Environment, r.Label, r.AWSAccount, r.FolderID, r.Selection, lockResources,
		r.Manifest, r.ManifestID, r.ApprovalRequired, r.AutoStart, r.State, r.WaitReason, r.RequestedBy, r.Via,
		r.ParentRunID, r.ScheduleID, r.TriggerID, created, skippedSteps, inputs,
		r.StartedByRunID, r.StartedByLegID, tree, requiresMet)
	run, err := scanRun(row)
	if err != nil {
		return Run{}, fmt.Errorf("insert run: %w", mapError(err))
	}

	stepIDs := make([]int64, len(steps))
	for i, s := range steps {
		changedAccounts := s.ChangedAccounts
		if changedAccounts == nil {
			changedAccounts = []string{} // a nil slice would be written as NULL
		}
		err := tx.QueryRow(ctx,
			`INSERT INTO run_steps (run_id, name, use, group_id, position, max_parallel, timeout_ns, needs, retry_attempts, retry_wait_ns, phase, allow_failure, batch_size, batch_wait_ns, changed_accounts)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, coalesce($8::jsonb, '[]'::jsonb), $9, $10, coalesce(nullif($11, ''), 'run'), $12, $13, $14, $15) RETURNING id`,
			run.ID, s.Name, s.Use, s.GroupID, s.Position, s.MaxParallel, int64(s.Timeout), s.Needs, s.RetryAttempts, int64(s.RetryWait), s.Phase, s.AllowFailure, s.BatchSize, int64(s.BatchWait), changedAccounts).Scan(&stepIDs[i])
		if err != nil {
			return Run{}, fmt.Errorf("insert run step %q: %w", s.Name, mapError(err))
		}
	}
	for i, l := range legs {
		l.RunID = run.ID
		if l.StepID != nil {
			idx := *l.StepID
			if idx < 0 || idx >= int64(len(stepIDs)) {
				return Run{}, fmt.Errorf("insert run leg %d: %w: step index %d out of range", i, ErrInvalid, idx)
			}
			id := stepIDs[idx]
			l.StepID = &id
		}
		if _, err := InsertLeg(ctx, tx, l); err != nil {
			return Run{}, fmt.Errorf("insert run leg %d: %w", i, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return Run{}, fmt.Errorf("insert run: %w", mapError(err))
	}
	return run, nil
}

// GetRun returns ErrNotFound for an unknown id.
func GetRun(ctx context.Context, db DBTX, id int64) (Run, error) {
	r, err := scanRun(db.QueryRow(ctx, "SELECT "+runColumns+" FROM runs WHERE id = $1", id))
	if err != nil {
		return Run{}, fmt.Errorf("get run: %w", mapError(err))
	}
	return r, nil
}

// LockRun reads a run and locks its row until the transaction ends (SELECT ...
// FOR NO KEY UPDATE, which unlike FOR UPDATE does not block inserts that only
// reference the run, such as log lines). Every state change of a run starts with this, so two
// orchestrators never advance one run at the same time. ErrNotFound for an
// unknown id.
func LockRun(ctx context.Context, tx DBTX, id int64) (Run, error) {
	r, err := scanRun(tx.QueryRow(ctx, "SELECT "+runColumns+" FROM runs WHERE id = $1 FOR NO KEY UPDATE", id))
	if err != nil {
		return Run{}, fmt.Errorf("lock run: %w", mapError(err))
	}
	return r, nil
}

// CountRuns counts the runs matching the filter, ignoring BeforeID, Offset, Limit and the order.
func CountRuns(ctx context.Context, db DBTX, f RunFilter) (int, error) {
	f.BeforeID = 0
	where, args := runWhere(f)
	query := "SELECT count(*) FROM runs"
	if where != "" {
		query += " WHERE " + where
	}
	var n int
	if err := db.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count runs: %w", mapError(err))
	}
	return n, nil
}

// ListRuns returns runs newest first (by id), or in the order f.Sort and f.Asc give.
func ListRuns(ctx context.Context, db DBTX, f RunFilter) ([]Run, error) {
	if f.Sort != "" && runSortExpressions[f.Sort] == "" {
		return nil, fmt.Errorf("list runs: %w: unknown sort %q", ErrInvalid, f.Sort)
	}
	if f.BeforeID != 0 && !f.IsDefaultRunOrder() {
		return nil, fmt.Errorf("list runs: %w: before pages only the default order", ErrInvalid)
	}
	query, args := runListQuery(f)
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", mapError(err))
	}
	defer rows.Close()
	runs := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("list runs: %w", mapError(err))
		}
		runs = append(runs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list runs: %w", mapError(err))
	}
	return runs, nil
}

// LastSucceededRun finds the newest deploy run that succeeded before run, of the same job source and
// environment: what the run changed is measured against it. found is false when there is none.
func LastSucceededRun(ctx context.Context, db DBTX, run Run) (Run, bool, error) {
	r, err := scanRun(db.QueryRow(ctx, "SELECT "+runColumns+` FROM runs
		WHERE job_source_id = $1 AND environment = $2 AND kind = 'deploy' AND state = 'succeeded' AND id < $3
		ORDER BY id DESC LIMIT 1`, run.JobSourceID, run.Environment, run.ID))
	if errors.Is(mapError(err), ErrNotFound) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("last succeeded run: %w", mapError(err))
	}
	return r, true, nil
}

// RunsBetween counts the runs of a job source in an environment whose id lies strictly between after and before,
// and how many of them failed (failed or partially succeeded).
func RunsBetween(ctx context.Context, db DBTX, jobSourceID int64, environment string, after, before int64) (count, failed int, err error) {
	err = db.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE state IN ('failed', 'partially_succeeded')) FROM runs
		WHERE job_source_id = $1 AND environment = $2 AND id > $3 AND id < $4`, jobSourceID, environment, after, before).Scan(&count, &failed)
	if err != nil {
		return 0, 0, fmt.Errorf("runs between: %w", mapError(err))
	}
	return count, failed, nil
}

// runListQuery builds the SQL of ListRuns and its arguments.
func runListQuery(f RunFilter) (string, []any) {
	where, args := runWhere(f)
	limit := f.Limit
	if limit <= 0 {
		limit = defaultRunListLimit
	}
	if limit > maxRunListLimit {
		limit = maxRunListLimit
	}
	args = append(args, limit)
	query := "SELECT " + runColumns + " FROM runs"
	if where != "" {
		query += " WHERE " + where
	}
	query += " ORDER BY " + runOrderBy(f)
	query += fmt.Sprintf(" LIMIT $%d", len(args))
	if f.Offset > 0 {
		args = append(args, f.Offset)
		query += fmt.Sprintf(" OFFSET $%d", len(args))
	}
	return query, args
}

// runOrderBy is the ORDER BY of a run list; the key was checked against runSortExpressions.
func runOrderBy(f RunFilter) string {
	key := f.Sort
	if key == "" {
		key = RunSortStarted
	}
	direction := "DESC"
	if f.Asc {
		direction = "ASC"
	}
	if key == RunSortStarted || key == RunSortRun {
		return "runs.id " + direction
	}
	return runSortExpressions[key] + " " + direction + " NULLS LAST, runs.id DESC"
}

// runWhere builds the WHERE conditions (joined by AND, without the keyword) and their arguments.
func runWhere(f RunFilter) (string, []any) {
	var where []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if f.JobSourceID != 0 {
		add("job_source_id = $%d", f.JobSourceID)
	}
	if f.Environment != "" {
		add("environment = $%d", f.Environment)
	}
	if len(f.States) > 0 {
		add("state = ANY($%d)", f.States)
	}
	if f.Query != "" {
		args = append(args, "%"+escapeLike(f.Query)+"%")
		n := len(args)
		where = append(where, fmt.Sprintf(
			`(job_id ILIKE $%[1]d OR label ILIKE $%[1]d OR environment ILIKE $%[1]d OR manifest_id ILIKE $%[1]d OR id::text ILIKE $%[1]d)`, n))
	}
	if f.BeforeID != 0 {
		add("id < $%d", f.BeforeID)
	}
	if f.Label != "" {
		add("label = $%d", f.Label)
	}
	if f.Service != "" {
		add(`EXISTS (SELECT 1 FROM legs l WHERE l.run_id = runs.id AND l.kind = 'step' AND l.version <> '' AND l.service = $%d)`, f.Service)
	}
	if !f.Since.IsZero() {
		add("created_at >= $%d", f.Since)
	}
	if !f.Until.IsZero() {
		add("created_at < $%d", f.Until)
	}
	if len(f.JobSourceIDs) > 0 {
		add("job_source_id = ANY($%d)", f.JobSourceIDs)
	}
	if len(f.Environments) > 0 {
		add("environment = ANY($%d)", f.Environments)
	}
	if len(f.Labels) > 0 {
		add("label = ANY($%d)", f.Labels)
	}
	if len(f.RequestedBy) > 0 {
		add("requested_by = ANY($%d)", f.RequestedBy)
	}
	return strings.Join(where, " AND "), args
}

// escapeLike makes s match literally inside a LIKE pattern.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// ActiveRunIDs returns, in ascending order, every run not in a final state.
func ActiveRunIDs(ctx context.Context, db DBTX) ([]int64, error) {
	rows, err := db.Query(ctx, "SELECT id FROM runs WHERE state NOT IN "+FinalRunStatesSQL+" ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("active run ids: %w", mapError(err))
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("active run ids: %w", mapError(err))
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("active run ids: %w", mapError(err))
	}
	return ids, nil
}

// UpdateRunState sets the state and wait reason and stamps state_changed_at
// with at only when the state actually changes (a same-state write keeps the
// stamp, so expiry clocks are not restarted). A run in a final state is never
// changed: ErrRunFinal. started_at is set
// the first time the run is running, finished_at when it enters a final state.
// The caller holds the run lock (LockRun) and decides whether the move is
// legal; the store only checks the state is a known value (ErrInvalid).
func UpdateRunState(ctx context.Context, tx DBTX, id int64, state, waitReason string, at time.Time) error {
	// One statement: the update and, when it moved the run into a final state,
	// the additions to metric_totals, so the totals commit or roll back with the
	// run. The total rows are inserted in the order of name, then le, which is
	// the same for every writer, so two transactions cannot wait on each other.
	var updated int
	err := tx.QueryRow(ctx,
		`WITH upd AS (
			UPDATE runs SET state = $2, wait_reason = $3, state_changed_at = CASE WHEN state IS DISTINCT FROM $2 THEN $4 ELSE state_changed_at END,
				started_at = CASE WHEN $2 = 'running' THEN coalesce(started_at, $4) ELSE started_at END,
				finished_at = CASE WHEN $2 IN `+FinalRunStatesSQL+` THEN $4 ELSE finished_at END
			WHERE id = $1 AND state NOT IN `+FinalRunStatesSQL+`
			RETURNING kind, state, environment, started_at, finished_at
		), fin AS (
			SELECT kind, state, environment, started_at IS NOT NULL AS started,
				greatest(0, extract(epoch FROM finished_at - started_at))::float8 AS seconds
			FROM upd WHERE state IN `+FinalRunStatesSQL+`
		), added AS (
			SELECT 'runs_finished' AS name, kind, state, environment, 0::float8 AS le, 1::float8 AS value FROM fin
			UNION ALL
			SELECT 'run_duration_bucket', kind, '', '', coalesce((SELECT min(b) FROM unnest($5::float8[]) AS b WHERE b >= seconds), 'Infinity'::float8), 1
			FROM fin WHERE started
			UNION ALL
			SELECT 'run_duration_sum', kind, '', '', 0, seconds FROM fin WHERE started
		), ins AS (
			INSERT INTO metric_totals (name, kind, state, environment, le, value)
			SELECT name, kind, state, environment, le, value FROM added
			ORDER BY name COLLATE "C", kind COLLATE "C", state COLLATE "C", environment COLLATE "C", le
			ON CONFLICT (name, kind, state, environment, le) DO UPDATE SET value = metric_totals.value + EXCLUDED.value
		)
		SELECT count(*) FROM upd`, id, state, waitReason, dbTime(at), RunDurationBuckets).Scan(&updated)
	if err != nil {
		return fmt.Errorf("update run state: %w", mapError(err))
	}
	if updated == 1 {
		if err := recordRunWait(ctx, tx, id, state, waitReason, at); err != nil {
			return fmt.Errorf("update run state: %w", mapError(err))
		}
		return nil
	}
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM runs WHERE id = $1)", id).Scan(&exists); err != nil {
		return fmt.Errorf("update run state: %w", mapError(err))
	}
	if !exists {
		return fmt.Errorf("update run state: %w", ErrNotFound)
	}
	return fmt.Errorf("update run state: %w", ErrRunFinal)
}

// MarkPhaseStarted records, once, when the run released the steps of a phase
// (PhaseOnFailure, PhaseOnSuccess or PhaseAlways). A second call keeps the first
// time. The caller holds the run lock.
func MarkPhaseStarted(ctx context.Context, tx DBTX, id int64, phase string, at time.Time) error {
	var column string
	switch phase {
	case PhaseOnFailure:
		column = "failure_steps_started_at"
	case PhaseOnSuccess:
		column = "success_steps_started_at"
	case PhaseAlways:
		column = "always_steps_started_at"
	default:
		return fmt.Errorf("mark %s steps started: %w: not a phase that is held back", phase, ErrInvalid)
	}
	tag, err := tx.Exec(ctx,
		"UPDATE runs SET "+column+" = coalesce("+column+", $2) WHERE id = $1", id, dbTime(at))
	if err != nil {
		return fmt.Errorf("mark %s steps started: %w", phase, mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("mark %s steps started: %w", phase, ErrNotFound)
	}
	return nil
}

// SetRestoreNote records why the automatic restore of a failed run was not
// made. The caller holds the run lock.
func SetRestoreNote(ctx context.Context, tx DBTX, id int64, note string) error {
	tag, err := tx.Exec(ctx, "UPDATE runs SET restore_note = $2 WHERE id = $1", id, note)
	if err != nil {
		return fmt.Errorf("set restore note: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set restore note: %w", ErrNotFound)
	}
	return nil
}

// SetEndReason records why a run ended. The caller holds the run lock and sets
// it together with the move to a final state.
func SetEndReason(ctx context.Context, tx DBTX, id int64, reason string) error {
	tag, err := tx.Exec(ctx, "UPDATE runs SET end_reason = $2 WHERE id = $1", id, reason)
	if err != nil {
		return fmt.Errorf("set end reason: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set end reason: %w", ErrNotFound)
	}
	return nil
}

// SetManifest stores the resolved plan and its id.
func SetManifest(ctx context.Context, tx DBTX, id int64, manifest []byte, manifestID string) error {
	tag, err := tx.Exec(ctx, "UPDATE runs SET manifest = $2, manifest_id = $3 WHERE id = $1", id, manifest, manifestID)
	if err != nil {
		return fmt.Errorf("set manifest: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set manifest: %w", ErrNotFound)
	}
	return nil
}

// RequestCancel records who asked for the run to be cancelled and when. The
// first request wins; later ones change nothing and are not an error.
func RequestCancel(ctx context.Context, tx DBTX, id, by int64, at time.Time) error {
	tag, err := tx.Exec(ctx,
		`UPDATE runs SET cancel_requested_by = coalesce(cancel_requested_by, $2),
			cancel_requested_at = coalesce(cancel_requested_at, $3) WHERE id = $1`, id, by, dbTime(at))
	if err != nil {
		return fmt.Errorf("request cancel: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("request cancel: %w", ErrNotFound)
	}
	return nil
}

// StepsOfRun returns the run's steps in position order.
func StepsOfRun(ctx context.Context, db DBTX, runID int64) ([]RunStep, error) {
	rows, err := db.Query(ctx,
		`SELECT id, run_id, name, use, group_id, position, max_parallel, timeout_ns, needs, retry_attempts, retry_wait_ns, phase, allow_failure, batch_size, batch_wait_ns, changed_accounts
		 FROM run_steps WHERE run_id = $1 ORDER BY position`, runID)
	if err != nil {
		return nil, fmt.Errorf("steps of run: %w", mapError(err))
	}
	defer rows.Close()
	steps := []RunStep{}
	for rows.Next() {
		var s RunStep
		var timeout, retryWait, batchWait int64
		if err := rows.Scan(&s.ID, &s.RunID, &s.Name, &s.Use, &s.GroupID, &s.Position, &s.MaxParallel, &timeout, &s.Needs, &s.RetryAttempts, &retryWait, &s.Phase, &s.AllowFailure, &s.BatchSize, &batchWait, &s.ChangedAccounts); err != nil {
			return nil, fmt.Errorf("steps of run: %w", mapError(err))
		}
		s.Timeout = time.Duration(timeout)
		s.RetryWait = time.Duration(retryWait)
		s.BatchWait = time.Duration(batchWait)
		steps = append(steps, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("steps of run: %w", mapError(err))
	}
	return steps, nil
}

// RunNames are the display names a run's screens show: the job source's title and the requester's name
// (their email when they have no name).
type RunNames struct {
	JobName, RequestedByName string
	// ScheduleName names the schedule that started the run; empty for a run no
	// schedule started. The run ran as RequestedByName, not as the schedule's
	// current owner, who may be someone who edited it since.
	ScheduleName string
	// TriggerName names the trigger that started the run, as ScheduleName does.
	TriggerName string
}

// NamesOfRuns reads the names of the given runs in one query. A run id that does not exist is absent from the map.
func NamesOfRuns(ctx context.Context, db DBTX, runIDs []int64) (map[int64]RunNames, error) {
	rows, err := db.Query(ctx,
		`SELECT r.id, js.title, COALESCE(NULLIF(u.name, ''), u.email),
			COALESCE(sc.name, ''), COALESCE(tr.name, '')
		 FROM runs r
		 JOIN job_sources js ON js.id = r.job_source_id
		 JOIN users u ON u.id = r.requested_by
		 LEFT JOIN schedules sc ON sc.id = r.schedule_id
		 LEFT JOIN triggers tr ON tr.id = r.trigger_id
		 WHERE r.id = ANY($1)`, runIDs)
	if err != nil {
		return nil, fmt.Errorf("names of runs: %w", mapError(err))
	}
	defer rows.Close()
	names := make(map[int64]RunNames, len(runIDs))
	for rows.Next() {
		var id int64
		var n RunNames
		if err := rows.Scan(&id, &n.JobName, &n.RequestedByName, &n.ScheduleName, &n.TriggerName); err != nil {
			return nil, fmt.Errorf("names of runs: %w", mapError(err))
		}
		names[id] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("names of runs: %w", mapError(err))
	}
	return names, nil
}

// StepNamesOfRuns maps every step id of the given runs to its name, in one query.
func StepNamesOfRuns(ctx context.Context, db DBTX, runIDs []int64) (map[int64]string, error) {
	rows, err := db.Query(ctx, `SELECT id, name FROM run_steps WHERE run_id = ANY($1)`, runIDs)
	if err != nil {
		return nil, fmt.Errorf("step names of runs: %w", mapError(err))
	}
	defer rows.Close()
	names := map[int64]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("step names of runs: %w", mapError(err))
		}
		names[id] = name
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("step names of runs: %w", mapError(err))
	}
	return names, nil
}

// AllowFailureStepIDsOfRuns lists the ids of the steps of the given runs that
// allow a leg to fail without failing the run, in one query.
func AllowFailureStepIDsOfRuns(ctx context.Context, db DBTX, runIDs []int64) (map[int64]bool, error) {
	rows, err := db.Query(ctx, `SELECT id FROM run_steps WHERE run_id = ANY($1) AND allow_failure`, runIDs)
	if err != nil {
		return nil, fmt.Errorf("allow_failure steps of runs: %w", mapError(err))
	}
	defer rows.Close()
	ids := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("allow_failure steps of runs: %w", mapError(err))
		}
		ids[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("allow_failure steps of runs: %w", mapError(err))
	}
	return ids, nil
}

// AfterStepIDsOfRuns lists the ids of the steps of the given runs that belong to
// a block that runs after the run's ordinary steps (on_failure, on_success or
// always), with the phase of each, in one query.
func AfterStepIDsOfRuns(ctx context.Context, db DBTX, runIDs []int64) (map[int64]string, error) {
	rows, err := db.Query(ctx, `SELECT id, phase FROM run_steps WHERE run_id = ANY($1) AND phase <> $2`, runIDs, PhaseRun)
	if err != nil {
		return nil, fmt.Errorf("steps after the run: %w", mapError(err))
	}
	defer rows.Close()
	phases := map[int64]string{}
	for rows.Next() {
		var id int64
		var phase string
		if err := rows.Scan(&id, &phase); err != nil {
			return nil, fmt.Errorf("steps after the run: %w", mapError(err))
		}
		phases[id] = phase
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("steps after the run: %w", mapError(err))
	}
	return phases, nil
}

// AutomaticRestoreOf is the restore run a failed run asked for itself (its
// job's on_failure.restore); false when there is none.
func AutomaticRestoreOf(ctx context.Context, db DBTX, runID int64) (int64, bool, error) {
	var id int64
	err := db.QueryRow(ctx, `SELECT id FROM runs WHERE parent_run_id = $1 AND kind = 'restore' AND via = 'on_failure' ORDER BY id LIMIT 1`, runID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("automatic restore of run %d: %w", runID, mapError(err))
	}
	return id, true, nil
}

// ChildrenOfRun lists the runs the given run's run-job legs started, in id order.
func ChildrenOfRun(ctx context.Context, db DBTX, runID int64) ([]Run, error) {
	rows, err := db.Query(ctx, "SELECT "+runColumns+" FROM runs WHERE started_by_run_id = $1 ORDER BY id", runID)
	if err != nil {
		return nil, fmt.Errorf("children of run: %w", mapError(err))
	}
	defer rows.Close()
	runs := []Run{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, fmt.Errorf("children of run: %w", mapError(err))
		}
		runs = append(runs, r)
	}
	return runs, rows.Err()
}

// ChildOfLeg returns the run the run-job leg started; found is false before it did.
func ChildOfLeg(ctx context.Context, db DBTX, legID int64) (run Run, found bool, err error) {
	run, err = scanRun(db.QueryRow(ctx, "SELECT "+runColumns+" FROM runs WHERE started_by_leg_id = $1", legID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("child of leg: %w", mapError(err))
	}
	return run, true, nil
}

// SetRunRequiresMet rewrites runs.requires_met: met is the JSON list of
// RequiresMet (nil or empty means none). ErrNotFound for an unknown run.
func SetRunRequiresMet(ctx context.Context, db DBTX, runID int64, met []byte) error {
	if len(met) == 0 {
		met = []byte("[]")
	}
	tag, err := db.Exec(ctx, "UPDATE runs SET requires_met = $2::jsonb WHERE id = $1", runID, met)
	if err != nil {
		return fmt.Errorf("set run requires_met: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set run requires_met: %w", ErrNotFound)
	}
	return nil
}

// RunFilterChoice is a job or a person a run list can be filtered by.
type RunFilterChoice struct {
	ID   int64
	Name string
}

// RunFilterChoices are the values that occur in runs, each list sorted.
type RunFilterChoices struct {
	Environments, Labels []string
	Jobs, People         []RunFilterChoice
}

// RunFilterValues lists the environments, labels, jobs and requesters that occur in runs. A job is named as the
// run list names it: the job source's title, else the job id of its newest run. A person is named by their name,
// else their email.
func RunFilterValues(ctx context.Context, db DBTX) (RunFilterChoices, error) {
	out := RunFilterChoices{Environments: []string{}, Labels: []string{}, Jobs: []RunFilterChoice{}, People: []RunFilterChoice{}}
	// One scan of the table serves the three short lists; the groups it forms are few.
	rows, err := db.Query(ctx, `SELECT environment, label, requested_by FROM runs GROUP BY environment, label, requested_by`)
	if err != nil {
		return out, fmt.Errorf("run filter values: %w", mapError(err))
	}
	environments, labels, people := map[string]bool{}, map[string]bool{}, map[int64]bool{}
	for rows.Next() {
		var environment, label string
		var by int64
		if err := rows.Scan(&environment, &label, &by); err != nil {
			rows.Close()
			return out, fmt.Errorf("run filter values: %w", mapError(err))
		}
		environments[environment], people[by] = true, true
		if label != "" {
			labels[label] = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("run filter values: %w", mapError(err))
	}
	for name := range environments {
		out.Environments = append(out.Environments, name)
	}
	for name := range labels {
		out.Labels = append(out.Labels, name)
	}
	sort.Strings(out.Environments)
	sort.Strings(out.Labels)

	choices := func(query string, args ...any) ([]RunFilterChoice, error) {
		rows, err := db.Query(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var list []RunFilterChoice
		for rows.Next() {
			var c RunFilterChoice
			if err := rows.Scan(&c.ID, &c.Name); err != nil {
				return nil, err
			}
			list = append(list, c)
		}
		return list, rows.Err()
	}
	if out.Jobs, err = choices(`SELECT js.id, coalesce(nullif(js.title, ''), newest.job_id)
		FROM job_sources js
		JOIN LATERAL (SELECT job_id FROM runs WHERE job_source_id = js.id ORDER BY id DESC LIMIT 1) newest ON true
		ORDER BY lower(coalesce(nullif(js.title, ''), newest.job_id)), js.id`); err != nil {
		return out, fmt.Errorf("run filter values: jobs: %w", mapError(err))
	}
	ids := make([]int64, 0, len(people))
	for id := range people {
		ids = append(ids, id)
	}
	if out.People, err = choices(`SELECT id, coalesce(nullif(name, ''), email) FROM users WHERE id = ANY($1)
		ORDER BY lower(coalesce(nullif(name, ''), email)), id`, ids); err != nil {
		return out, fmt.Errorf("run filter values: people: %w", mapError(err))
	}
	return out, nil
}
