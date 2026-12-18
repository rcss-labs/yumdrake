package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrLegMoved is returned by SetLegState when the leg is not in a state from
// which the requested move is allowed, typically because a runner claimed it
// first. Nothing was changed.
var ErrLegMoved = errors.New("leg is not in a state that allows the move")

// Leg is one unit of work for a runner: the resolve, the revalidation, or one
// step for one service.
type Leg struct {
	ID, RunID        int64
	StepID           *int64 // nil for resolve and revalidate
	Kind             string // "resolve" | "revalidate" | "step"
	Service, Version string
	State            string
	Attempt          int
	// Try is which whole try of a retried step this is (1 for a step without
	// retry); RetryAt is when a leg waiting for its next try may be queued. Try
	// counts failed tries that were given up and begun again, Attempt counts
	// claims within one try.
	Try     int
	RetryAt *time.Time
	// Batch is the 1-based wave of a leg of a batched step; 0 means the step
	// has no batch.
	Batch      int
	Generation int64
	// LeaseExpiries counts how often the leg's lease ran out (queue.Sweep); a
	// graceful Release does not count. Attempt counts claims.
	LeaseExpiries   int
	RunnerID        string
	LeaseUntil      *time.Time
	CancelRequested bool
	Resume, Result  []byte // JSON
	FailureShort    string
	FailureDetail   string
	QueuedAt        *time.Time
	StartedAt       *time.Time
	FinishedAt      *time.Time
	// Input is what the orchestrator hands the runner for this leg (JSON; see
	// FreezesInput), so the runner needs no access to the tables it comes from.
	// Nil means nothing.
	Input []byte
	// Outputs are the values a succeeded run-code step wrote for later steps
	// (name to text); nil when it wrote none.
	Outputs map[string]string
}

// Op is one external change a leg makes, recorded before and after it is made.
// (LegID, Key) is unique: the key makes a repeated attempt find its own record.
type Op struct {
	ID, LegID      int64
	Seq            int
	Name, Key      string
	Intent, Result []byte
	State          string // "intended" | "done" | "failed"
	At             time.Time
}

const legColumns = `id, run_id, step_id, kind, service, version, state, attempt, generation, lease_expiries, runner_id,
	lease_until, cancel_requested, resume, result, failure_short, failure_detail,
	queued_at, started_at, finished_at, input, try, retry_at, outputs, batch`

func scanLeg(r rowScanner) (Leg, error) {
	var l Leg
	err := r.Scan(&l.ID, &l.RunID, &l.StepID, &l.Kind, &l.Service, &l.Version, &l.State, &l.Attempt,
		&l.Generation, &l.LeaseExpiries, &l.RunnerID, &l.LeaseUntil, &l.CancelRequested, &l.Resume, &l.Result,
		&l.FailureShort, &l.FailureDetail, &l.QueuedAt, &l.StartedAt, &l.FinishedAt, &l.Input, &l.Try, &l.RetryAt, &l.Outputs, &l.Batch)
	return l, err
}

// InsertLeg stores a leg; an empty State means "pending". ErrInvalid for an
// unknown kind or state, ErrInvalidReference for an unknown run or step.
func InsertLeg(ctx context.Context, tx DBTX, l Leg) (Leg, error) {
	if l.State == "" {
		l.State = "pending"
	}
	if l.Try == 0 {
		l.Try = 1
	}
	got, err := scanLeg(tx.QueryRow(ctx,
		`INSERT INTO legs (run_id, step_id, kind, service, version, state, attempt, generation, runner_id,
			lease_until, cancel_requested, resume, result, failure_short, failure_detail,
			queued_at, started_at, finished_at, input, try, retry_at, outputs, batch)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
		 RETURNING `+legColumns,
		l.RunID, l.StepID, l.Kind, l.Service, l.Version, l.State, l.Attempt, l.Generation, l.RunnerID,
		dbTimePtr(l.LeaseUntil), l.CancelRequested, l.Resume, l.Result, l.FailureShort, l.FailureDetail,
		dbTimePtr(l.QueuedAt), dbTimePtr(l.StartedAt), dbTimePtr(l.FinishedAt), l.Input, l.Try, dbTimePtr(l.RetryAt), l.Outputs, l.Batch))
	if err != nil {
		return Leg{}, fmt.Errorf("insert leg: %w", mapError(err))
	}
	return got, nil
}

// LegsOfRun returns the run's legs in id order.
func LegsOfRun(ctx context.Context, db DBTX, runID int64) ([]Leg, error) {
	return queryLegs(ctx, db, "legs of run", "SELECT "+legColumns+" FROM legs WHERE run_id = $1 ORDER BY id", runID)
}

// LegsOfRuns returns the legs of all the given runs in id order, in one query.
func LegsOfRuns(ctx context.Context, db DBTX, runIDs []int64) ([]Leg, error) {
	return queryLegs(ctx, db, "legs of runs", "SELECT "+legColumns+" FROM legs WHERE run_id = ANY($1) ORDER BY id", runIDs)
}

// ExpiredLegs returns claimed or running legs whose lease ended before now.
func ExpiredLegs(ctx context.Context, db DBTX, now time.Time) ([]Leg, error) {
	return queryLegs(ctx, db, "expired legs",
		"SELECT "+legColumns+" FROM legs WHERE state IN ('claimed', 'running') AND lease_until < $1 ORDER BY id", dbTime(now))
}

func queryLegs(ctx context.Context, db DBTX, what, query string, args ...any) ([]Leg, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, mapError(err))
	}
	defer rows.Close()
	legs := []Leg{}
	for rows.Next() {
		l, err := scanLeg(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", what, mapError(err))
		}
		legs = append(legs, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", what, mapError(err))
	}
	return legs, nil
}

// legMoves lists, per target state, the states the orchestrator may move a leg
// from. Runners own every other transition and write them conditionally on the
// generation they claimed.
var legMoves = map[string][]string{
	"queued":    {"pending", "unknown"},
	"skipped":   {"pending"},
	"cancelled": {"pending", "queued"},
	"succeeded": {"unknown"},
	"failed":    {"unknown"},
}

// SetLegState makes an orchestrator-side move: pending to queued, skipped or
// cancelled; queued to cancelled; unknown to succeeded, failed or queued. It is
// conditional on the leg's current state, so it cannot overwrite a runner that
// claimed the leg meanwhile: then nothing changes and it returns ErrLegMoved.
// A queued leg with an intended operation is never moved (its outcome is
// uncertain and a runner must reconcile it), also ErrLegMoved.
// ErrNotFound for an unknown leg, ErrInvalid for a target not in the list.
//
// Moving to queued sets queued_at and clears runner, lease and finish time (an
// unknown leg being given another try); settled targets set finished_at.
func SetLegState(ctx context.Context, tx DBTX, legID int64, state string, at time.Time) error {
	from, ok := legMoves[state]
	if !ok {
		return fmt.Errorf("set leg state: %w: %q is not an orchestrator move", ErrInvalid, state)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE legs SET state = $2,
			queued_at   = CASE WHEN $2 = 'queued' THEN $3 ELSE queued_at END,
			runner_id   = CASE WHEN $2 = 'queued' THEN '' ELSE runner_id END,
			lease_until = CASE WHEN $2 = 'queued' THEN NULL ELSE lease_until END,
			finished_at = CASE WHEN $2 = 'queued' THEN NULL ELSE coalesce(finished_at, $3) END
		 WHERE id = $1 AND state = ANY($4)
		   AND NOT (state = 'queued' AND EXISTS (
		       SELECT 1 FROM operations o WHERE o.leg_id = legs.id AND o.state = 'intended'))`, legID, state, dbTime(at), from)
	if err != nil {
		return fmt.Errorf("set leg state: %w", mapError(err))
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM legs WHERE id = $1)", legID).Scan(&exists); err != nil {
		return fmt.Errorf("set leg state: %w", mapError(err))
	}
	if !exists {
		return fmt.Errorf("set leg state: %w", ErrNotFound)
	}
	return fmt.Errorf("set leg state: %w", ErrLegMoved)
}

// FlagLegCancel asks the runner holding the leg to stop it.
func FlagLegCancel(ctx context.Context, tx DBTX, legID int64) error {
	tag, err := tx.Exec(ctx, "UPDATE legs SET cancel_requested = true WHERE id = $1", legID)
	if err != nil {
		return fmt.Errorf("flag leg cancel: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("flag leg cancel: %w", ErrNotFound)
	}
	return nil
}

// ActiveLegsOfOtherRuns counts the queued, claimed and running legs of runs
// other than runID: in the same environment, and per AWS account of accounts
// (an empty account never matches). The scheduler uses it to stay under the
// concurrency limits. byAccount has an entry for every account asked about.
// Legs that wait without a runner (run-job, approval) do not count.
func ActiveLegsOfOtherRuns(ctx context.Context, db DBTX, runID int64, environment string, accounts []string) (inEnvironment int, byAccount map[string]int, err error) {
	byAccount = map[string]int{}
	for _, account := range accounts {
		byAccount[account] = 0
	}
	err = db.QueryRow(ctx,
		`SELECT count(*)
		 FROM legs l JOIN runs r ON r.id = l.run_id
		 WHERE l.run_id <> $1 AND l.state IN ('queued', 'claimed', 'running') AND r.environment = $2
		   AND NOT EXISTS (SELECT 1 FROM run_steps st WHERE st.id = l.step_id AND st.use IN ('run-job', 'approval'))`,
		runID, environment).Scan(&inEnvironment)
	if err != nil {
		return 0, nil, fmt.Errorf("active legs of other runs: %w", mapError(err))
	}
	// A leg counts against its run's own account and against every account its
	// step changes (run_steps.changed_accounts).
	rows, err := db.Query(ctx,
		`SELECT a.account,
		        (SELECT count(*)
		         FROM legs l JOIN runs r ON r.id = l.run_id LEFT JOIN run_steps st ON st.id = l.step_id
		         WHERE l.run_id <> $1 AND l.state IN ('queued', 'claimed', 'running')
		           AND (st.use IS NULL OR st.use NOT IN ('run-job', 'approval'))
		           AND (r.aws_account = a.account OR a.account = ANY(st.changed_accounts)))
		 FROM unnest($2::text[]) AS a(account) WHERE a.account <> ''`,
		runID, accounts)
	if err != nil {
		return 0, nil, fmt.Errorf("active legs of other runs: %w", mapError(err))
	}
	defer rows.Close()
	for rows.Next() {
		var account string
		var n int
		if err := rows.Scan(&account, &n); err != nil {
			return 0, nil, fmt.Errorf("active legs of other runs: %w", mapError(err))
		}
		byAccount[account] = n
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("active legs of other runs: %w", mapError(err))
	}
	return inEnvironment, byAccount, nil
}

// GetLeg returns ErrNotFound for an unknown id.
func GetLeg(ctx context.Context, db DBTX, id int64) (Leg, error) {
	l, err := scanLeg(db.QueryRow(ctx, "SELECT "+legColumns+" FROM legs WHERE id = $1", id))
	if err != nil {
		return Leg{}, fmt.Errorf("get leg: %w", mapError(err))
	}
	return l, nil
}

// OpsOfLeg returns the leg's operations in seq order.
func OpsOfLeg(ctx context.Context, db DBTX, legID int64) ([]Op, error) {
	rows, err := db.Query(ctx,
		`SELECT `+OpColumns+`
		 FROM operations WHERE leg_id = $1 ORDER BY seq`, legID)
	if err != nil {
		return nil, fmt.Errorf("ops of leg: %w", mapError(err))
	}
	defer rows.Close()
	ops := []Op{}
	for rows.Next() {
		op, err := scanOp(rows)
		if err != nil {
			return nil, fmt.Errorf("ops of leg: %w", mapError(err))
		}
		ops = append(ops, op)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ops of leg: %w", mapError(err))
	}
	return ops, nil
}

// OpColumns is the column list ScanOp reads, for queries written outside the
// store package (the queue writes its own generation-checked SQL).
const OpColumns = `id, leg_id, seq, name, key, intent, result, state, at`

// ScanOp reads one row selected with OpColumns.
func ScanOp(r interface{ Scan(dest ...any) error }) (Op, error) { return scanOp(r) }

func scanOp(r rowScanner) (Op, error) {
	var o Op
	err := r.Scan(&o.ID, &o.LegID, &o.Seq, &o.Name, &o.Key, &o.Intent, &o.Result, &o.State, &o.At)
	return o, err
}

// LegsWithIntendedOperation returns the ids of the run's legs that have an
// operation still in the intended state: the external change may have been made
// and nobody has recorded the outcome.
func LegsWithIntendedOperation(ctx context.Context, db DBTX, runID int64) (map[int64]bool, error) {
	rows, err := db.Query(ctx,
		`SELECT DISTINCT o.leg_id FROM operations o JOIN legs l ON l.id = o.leg_id
		 WHERE l.run_id = $1 AND o.state = 'intended'`, runID)
	if err != nil {
		return nil, fmt.Errorf("legs with intended operations: %w", mapError(err))
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("legs with intended operations: %w", mapError(err))
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("legs with intended operations: %w", mapError(err))
	}
	return out, nil
}

// ServicesWithDoneOperation returns, sorted and without repeats, the services
// of the run's step legs that have an operation in state done with one of the
// given names: the services the run really changed. The list is never nil.
func ServicesWithDoneOperation(ctx context.Context, db DBTX, runID int64, names ...string) ([]string, error) {
	rows, err := db.Query(ctx,
		`SELECT DISTINCT l.service FROM operations o JOIN legs l ON l.id = o.leg_id
		 WHERE l.run_id = $1 AND l.kind = 'step' AND o.state = 'done' AND o.name = ANY($2)
		 ORDER BY l.service`, runID, names)
	if err != nil {
		return nil, fmt.Errorf("services with done operations: %w", mapError(err))
	}
	defer rows.Close()
	services := []string{}
	for rows.Next() {
		var service string
		if err := rows.Scan(&service); err != nil {
			return nil, fmt.Errorf("services with done operations: %w", mapError(err))
		}
		services = append(services, service)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("services with done operations: %w", mapError(err))
	}
	return services, nil
}

// RetryLeg gives a failed leg its next try: the leg goes back to pending on
// try fromTry+1, to be queued once wait has passed, and starts clean. Its
// operations, checkpoint, result and failure of the failed try are dropped (its
// run time is added to failed_tries_ns first), so
// nothing the executor recorded for try fromTry makes the new try think its
// work is done; generation and log stay (the generation only grows, it fences
// stale runners). line, when not empty, is added to the leg's log as the leg
// is reset.
//
// The move is conditional on the leg still being failed on fromTry, so two
// orchestrators advancing one run cannot both begin the next try or skip one:
// the loser gets ErrLegMoved and changes nothing.
func RetryLeg(ctx context.Context, tx DBTX, legID int64, fromTry int, wait time.Duration, now time.Time, line string) error {
	var runID int64
	err := tx.QueryRow(ctx,
		`UPDATE legs SET state = 'pending', try = try + 1,
			failed_tries_ns = failed_tries_ns + coalesce((extract(epoch FROM finished_at - started_at) * 1e9)::bigint, 0),
			retry_at = $3::timestamptz + make_interval(secs => $4::float8),
			attempt = 0, lease_expiries = 0, runner_id = '', lease_until = NULL, cancel_requested = false,
			resume = NULL, result = NULL, outputs = NULL, failure_short = '', failure_detail = '',
			queued_at = NULL, started_at = NULL, finished_at = NULL
		 WHERE id = $1 AND state = 'failed' AND try = $2
		 RETURNING run_id`, legID, fromTry, dbTime(now), wait.Seconds()).Scan(&runID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("retry leg: %w", ErrLegMoved)
	}
	if err != nil {
		return fmt.Errorf("retry leg: %w", mapError(err))
	}
	if _, err := tx.Exec(ctx, "DELETE FROM operations WHERE leg_id = $1", legID); err != nil {
		return fmt.Errorf("retry leg: drop operations: %w", mapError(err))
	}
	if line == "" {
		return nil
	}
	return AppendLegLine(ctx, tx, runID, legID, "warn", line, now)
}

// GiveUpLeg puts prefix in front of the failure reason of a leg that failed its
// last try, once: a reason that already starts with it is left alone. It does
// nothing for a leg that is not failed on try.
func GiveUpLeg(ctx context.Context, tx DBTX, legID int64, try int, prefix string) error {
	_, err := tx.Exec(ctx,
		`UPDATE legs SET failure_short = $3 || failure_short
		 WHERE id = $1 AND state = 'failed' AND try = $2 AND left(failure_short, length($3)) <> $3`, legID, try, prefix)
	if err != nil {
		return fmt.Errorf("give up leg: %w", mapError(err))
	}
	return nil
}

// SettleLeg ends a pending leg the orchestrator carries out itself (a
// slack-message leg) as succeeded or failed, without a runner ever having held
// it. It is conditional on the leg still being pending, so two orchestrators
// cannot both settle it: the loser gets ErrLegMoved and changes nothing.
func SettleLeg(ctx context.Context, tx DBTX, legID int64, state, failureShort string, at time.Time) error {
	if state != "succeeded" && state != "failed" {
		return fmt.Errorf("settle leg: %w: %q is not an outcome", ErrInvalid, state)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE legs SET state = $2, failure_short = $3, started_at = $4, finished_at = $4
		 WHERE id = $1 AND state = 'pending'`, legID, state, failureShort, dbTime(at))
	if err != nil {
		return fmt.Errorf("settle leg: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("settle leg: %w", ErrLegMoved)
	}
	return nil
}

// SkipLeg ends a pending leg as skipped, with reason as its failure_short (a
// batched step's later wave that is not started because an earlier one did not
// succeed). It is conditional on the leg still being pending, so a leg that
// was queued meanwhile is not touched: then it returns ErrLegMoved. An
// unknown leg is ErrNotFound. A finish time the leg already has is kept.
func SkipLeg(ctx context.Context, tx DBTX, legID int64, reason string, at time.Time) error {
	tag, err := tx.Exec(ctx,
		`UPDATE legs SET state = 'skipped', failure_short = $2, finished_at = coalesce(finished_at, $3)
		 WHERE id = $1 AND state = 'pending'`, legID, reason, dbTime(at))
	if err != nil {
		return fmt.Errorf("skip leg: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM legs WHERE id = $1)", legID).Scan(&exists); err != nil {
			return fmt.Errorf("skip leg: %w", mapError(err))
		}
		if !exists {
			return fmt.Errorf("skip leg: %w", ErrNotFound)
		}
		return fmt.Errorf("skip leg: %w", ErrLegMoved)
	}
	return nil
}

// LegOutputs returns the outputs of the succeeded leg of the run's step stepName
// for service: nil when there is no such leg or it wrote none.
func LegOutputs(ctx context.Context, db DBTX, runID int64, stepName, service string) (map[string]string, error) {
	var outputs map[string]string
	err := db.QueryRow(ctx, `SELECT l.outputs FROM legs l JOIN run_steps st ON st.id = l.step_id
		WHERE l.run_id = $1 AND st.name = $2 AND l.state = 'succeeded'
		  AND (l.service = $3 OR st.use = 'run-job')`, runID, stepName, service).Scan(&outputs)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("leg outputs: %w", mapError(err))
	}
	return outputs, nil
}

// StartChildLeg moves a pending run-job leg to running: it now waits for the run
// it started, and no runner ever holds it. It is conditional on the leg still
// being pending, so two orchestrators cannot both start the child: the loser
// gets ErrLegMoved and changes nothing.
func StartChildLeg(ctx context.Context, tx DBTX, legID int64, at time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE legs SET state = 'running', started_at = $2 WHERE id = $1 AND state = 'pending'`, legID, dbTime(at))
	if err != nil {
		return fmt.Errorf("start child leg: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("start child leg: %w", ErrLegMoved)
	}
	return nil
}

// SettleChildLeg ends a run-job leg that waits for its child: succeeded, failed
// or cancelled, with the fixed outputs of the step. It is conditional on the leg
// still running and never held by a runner, so a leg is settled once.
func SettleChildLeg(ctx context.Context, tx DBTX, legID int64, state, failureShort, failureDetail string, outputs map[string]string, at time.Time) error {
	if state != "succeeded" && state != "failed" && state != "cancelled" {
		return fmt.Errorf("settle child leg: %w: %q is not an outcome", ErrInvalid, state)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE legs SET state = $2, failure_short = $3, failure_detail = $4, outputs = $5, finished_at = $6
		 WHERE id = $1 AND state = 'running' AND runner_id = ''`, legID, state, failureShort, failureDetail, outputs, dbTime(at))
	if err != nil {
		return fmt.Errorf("settle child leg: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("settle child leg: %w", ErrLegMoved)
	}
	return nil
}

// SetLegFailureShort writes the reason a leg will end with, for a leg that is
// still running (the timeout of a run-job leg that waits for its child to stop).
func SetLegFailureShort(ctx context.Context, tx DBTX, legID int64, reason string) error {
	if _, err := tx.Exec(ctx, "UPDATE legs SET failure_short = $2, cancel_requested = true WHERE id = $1", legID, reason); err != nil {
		return fmt.Errorf("set leg failure reason: %w", mapError(err))
	}
	return nil
}
