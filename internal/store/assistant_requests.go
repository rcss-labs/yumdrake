package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// SQLSTATE PostgreSQL reports when text is not a valid uuid.
const invalidUUIDText = "22P02"

// requestIDError maps an id that is not a uuid to ErrNotFound, so callers
// see a missing request rather than a database error.
func requestIDError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == invalidUUIDText {
		return ErrNotFound
	}
	return mapError(err)
}

// InsertAssistantRequest writes a new ledger row. A nil Context is stored as {}.
func InsertAssistantRequest(ctx context.Context, db DBTX, r AssistantRequest) error {
	contextJSON := []byte(r.Context)
	if len(contextJSON) == 0 {
		contextJSON = []byte("{}")
	}
	_, err := db.Exec(ctx, `INSERT INTO assistant_requests
(id, user_id, started_at, ended_at, task, provider, model, context, units_in, units_out, cost_micros, outcome)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12)`,
		r.ID, r.UserID, dbTime(r.StartedAt), dbTimePtr(r.EndedAt), r.Task, r.Provider, r.Model,
		string(contextJSON), r.UnitsIn, r.UnitsOut, r.CostMicros, r.Outcome)
	return mapError(err)
}

// AddAssistantUsage adds to the token and cost counters of one request. Pass priced false when no price of the
// model was known: the cost passed is then 0 and the request is marked unpriced, for BackfillAssistantRequestCosts.
// One unpriced part leaves the whole request unpriced.
func AddAssistantUsage(ctx context.Context, db DBTX, id string, unitsIn, unitsOut, costMicros int64, priced bool) error {
	_, err := db.Exec(ctx, `UPDATE assistant_requests
SET units_in = units_in + $2, units_out = units_out + $3, cost_micros = cost_micros + $4, priced = priced AND $5
WHERE id = $1`, id, unitsIn, unitsOut, costMicros, priced)
	return requestIDError(err)
}

// BackfillAssistantRequestCosts prices the unpriced requests of one provider and model started at or after since:
// it sets their cost from their units and marks them priced. It returns how many it changed.
func BackfillAssistantRequestCosts(ctx context.Context, db DBTX, provider, model string, since time.Time, price AssistantPrice) (int64, error) {
	tag, err := db.Exec(ctx, `UPDATE assistant_requests
SET cost_micros = round(units_in::numeric * $4 + units_out::numeric * $5)::bigint, priced = true
WHERE NOT priced AND provider = $1 AND model = $2 AND started_at >= $3`,
		provider, model, dbTime(since), price.In, price.Out)
	if err != nil {
		return 0, mapError(err)
	}
	return tag.RowsAffected(), nil
}

// CloseAssistantRequest records how a request ended. It changes only an open
// request, so a second call (or a call on a closed one) leaves it as it was.
func CloseAssistantRequest(ctx context.Context, db DBTX, id, outcome string, at time.Time) error {
	_, err := db.Exec(ctx, `UPDATE assistant_requests
SET ended_at = $2, outcome = $3
WHERE id = $1 AND ended_at IS NULL`, id, dbTime(at), outcome)
	return requestIDError(err)
}

// AssistantRequestByID returns one ledger row, or ErrNotFound.
func AssistantRequestByID(ctx context.Context, db DBTX, id string) (AssistantRequest, error) {
	var r AssistantRequest
	var contextJSON []byte
	err := db.QueryRow(ctx, `SELECT id, user_id, started_at, ended_at, task, provider, model, context,
       units_in, units_out, cost_micros, outcome, priced
FROM assistant_requests WHERE id = $1`, id).Scan(
		&r.ID, &r.UserID, &r.StartedAt, &r.EndedAt, &r.Task, &r.Provider, &r.Model, &contextJSON,
		&r.UnitsIn, &r.UnitsOut, &r.CostMicros, &r.Outcome, &r.Priced)
	if err != nil {
		return AssistantRequest{}, requestIDError(err)
	}
	r.Context = json.RawMessage(contextJSON)
	return r, nil
}

// SetAssistantFeedback stores the owner's rating of an answer: 1 helpful, -1 not helpful, nil to clear it. A
// request that does not exist or is another person's is ErrNotFound, so a rating cannot probe other people's ids.
func SetAssistantFeedback(ctx context.Context, db DBTX, id string, userID int64, feedback *int) error {
	tag, err := db.Exec(ctx, `UPDATE assistant_requests SET feedback = $3 WHERE id = $1 AND user_id = $2`, id, userID, feedback)
	if err != nil {
		return requestIDError(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// AssistantUnitsSince sums the tokens (in and out) of one user's requests
// started at or after since.
func AssistantUnitsSince(ctx context.Context, db DBTX, userID int64, since time.Time) (int64, error) {
	var units int64
	err := db.QueryRow(ctx, `SELECT COALESCE(SUM(units_in + units_out), 0)::bigint
FROM assistant_requests WHERE user_id = $1 AND started_at >= $2`, userID, dbTime(since)).Scan(&units)
	return units, mapError(err)
}

// AssistantCostSince sums the cost, in micros, of every user's requests
// started at or after since.
func AssistantCostSince(ctx context.Context, db DBTX, since time.Time) (int64, error) {
	var cost int64
	err := db.QueryRow(ctx, `SELECT COALESCE(SUM(cost_micros), 0)::bigint
FROM assistant_requests WHERE started_at >= $1`, dbTime(since)).Scan(&cost)
	return cost, mapError(err)
}

// CloseStaleAssistantRequests marks open requests started before startedBefore
// as failed, and returns how many it closed.
func CloseStaleAssistantRequests(ctx context.Context, db DBTX, startedBefore time.Time, at time.Time) (int64, error) {
	tag, err := db.Exec(ctx, `UPDATE assistant_requests
SET ended_at = $2, outcome = 'error'
WHERE ended_at IS NULL AND started_at < $1`, dbTime(startedBefore), dbTime(at))
	if err != nil {
		return 0, mapError(err)
	}
	return tag.RowsAffected(), nil
}

// PurgeAssistantRequests deletes requests started before startedBefore and
// returns how many it deleted. Their cards go with them.
func PurgeAssistantRequests(ctx context.Context, db DBTX, startedBefore time.Time) (int64, error) {
	tag, err := db.Exec(ctx, `DELETE FROM assistant_requests WHERE started_at < $1`, dbTime(startedBefore))
	if err != nil {
		return 0, mapError(err)
	}
	return tag.RowsAffected(), nil
}
