package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Limits of one activity page; a caller's Limit outside them is clamped.
const (
	activityMinLimit = 1
	activityMaxLimit = 500
)

// ListAssistantActivity returns the requests f selects, newest first. Reads
// are counted from the audit log from f.From on: a read cannot precede the
// request it belongs to.
func ListAssistantActivity(ctx context.Context, db DBTX, f AssistantActivityFilter) ([]AssistantActivityRow, error) {
	var out []AssistantActivityRow
	err := queryAssistantActivity(ctx, db, f, clampActivityLimit(f.Limit), func(r AssistantActivityRow) error {
		out = append(out, r)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list assistant activity: %w", err)
	}
	return out, nil
}

// EachAssistantActivity calls fn with every request f selects, newest first,
// from one query: f.Limit is ignored and f.Before still applies. It stops at
// the first error fn returns and returns it.
func EachAssistantActivity(ctx context.Context, db DBTX, f AssistantActivityFilter, fn func(AssistantActivityRow) error) error {
	if err := queryAssistantActivity(ctx, db, f, 0, fn); err != nil {
		return fmt.Errorf("each assistant activity: %w", err)
	}
	return nil
}

// queryAssistantActivity runs the activity query and hands each row to fn. A
// limit of 0 means no limit. The page of requests is chosen first, so the
// audit reads and the cards are looked up only for its ids.
func queryAssistantActivity(ctx context.Context, db DBTX, f AssistantActivityFilter, limit int, fn func(AssistantActivityRow) error) error {
	args := []any{dbTime(f.From), dbTime(f.To)}
	where := []string{"r.started_at >= $1", "r.started_at < $2"}
	add := func(condition string, values ...any) {
		args = append(args, values...)
		where = append(where, condition)
	}
	if f.Outcome != "" {
		add(fmt.Sprintf("r.outcome = $%d", len(args)+1), f.Outcome)
	}
	if f.UserID != 0 {
		add(fmt.Sprintf("r.user_id = $%d", len(args)+1), f.UserID)
	}
	if f.Before != nil {
		add(fmt.Sprintf("(r.started_at, r.id) < ($%d, $%d::uuid)", len(args)+1, len(args)+2), dbTime(*f.Before), f.BeforeID)
	}
	limitClause := ""
	if limit > 0 {
		args = append(args, limit)
		limitClause = "\nLIMIT $" + strconv.Itoa(len(args))
	}

	query := `WITH page AS (
    SELECT r.* FROM assistant_requests r
    WHERE ` + strings.Join(where, " AND ") + `
    ORDER BY r.started_at DESC, r.id DESC` + limitClause + `
)
SELECT r.id, r.user_id,
       CASE WHEN r.user_id = 0 THEN 'Weekly digests'
            ELSE COALESCE(NULLIF(u.name, ''), u.email, 'Deleted user #' || r.user_id) END, COALESCE(u.email, ''),
       r.started_at, r.ended_at, r.task, r.provider, r.model, r.context, COALESCE(reads.n, 0),
       r.units_in, r.units_out, r.cost_micros, r.outcome, COALESCE(card.kind, ''),
       COALESCE(r.feedback, 0)
FROM page r
LEFT JOIN users u ON u.id = r.user_id
LEFT JOIN (
    SELECT detail->>'request' AS request_id, COUNT(*) AS n
    FROM audit_log
    WHERE action = 'assistant.read' AND at >= $1
      AND detail->>'request' IN (SELECT id::text FROM page)
    GROUP BY detail->>'request'
) reads ON reads.request_id = r.id::text
LEFT JOIN (
    SELECT DISTINCT ON (request_id) request_id, kind
    FROM assistant_cards
    WHERE used_at IS NOT NULL AND created_at >= $1
      AND request_id IN (SELECT id FROM page)
    ORDER BY request_id, used_at, id
) card ON card.request_id = r.id
ORDER BY r.started_at DESC, r.id DESC`

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return mapError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var r AssistantActivityRow
		var contextJSON []byte
		if err := rows.Scan(&r.RequestID, &r.UserID, &r.Name, &r.Email, &r.StartedAt, &r.EndedAt,
			&r.Task, &r.Provider, &r.Model, &contextJSON, &r.Reads,
			&r.UnitsIn, &r.UnitsOut, &r.CostMicros, &r.Outcome, &r.CardUsed, &r.Feedback); err != nil {
			return fmt.Errorf("scan: %w", err)
		}
		r.Context = json.RawMessage(contextJSON)
		if err := fn(r); err != nil {
			return err
		}
	}
	return mapError(rows.Err())
}

func clampActivityLimit(limit int) int {
	return min(max(limit, activityMinLimit), activityMaxLimit)
}
