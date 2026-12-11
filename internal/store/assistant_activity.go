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
	args = append(args, clampActivityLimit(f.Limit))

	query := `SELECT r.id, r.user_id, COALESCE(NULLIF(u.name, ''), u.email, ''), r.started_at, r.ended_at,
       r.task, r.provider, r.model, r.context, COALESCE(reads.n, 0),
       r.units_in, r.units_out, r.cost_micros, r.outcome, COALESCE(card.kind, '')
FROM assistant_requests r
LEFT JOIN users u ON u.id = r.user_id
LEFT JOIN (
    SELECT detail->>'request' AS request_id, COUNT(*) AS n
    FROM audit_log
    WHERE action = 'assistant.read' AND at >= $1
    GROUP BY detail->>'request'
) reads ON reads.request_id = r.id::text
LEFT JOIN LATERAL (
    SELECT c.kind FROM assistant_cards c
    WHERE c.request_id = r.id AND c.used_at IS NOT NULL
    ORDER BY c.used_at, c.id LIMIT 1
) card ON true
WHERE ` + strings.Join(where, " AND ") + `
ORDER BY r.started_at DESC, r.id DESC
LIMIT $` + strconv.Itoa(len(args))

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list assistant activity: %w", mapError(err))
	}
	defer rows.Close()
	var out []AssistantActivityRow
	for rows.Next() {
		var r AssistantActivityRow
		var contextJSON []byte
		if err := rows.Scan(&r.RequestID, &r.UserID, &r.Name, &r.StartedAt, &r.EndedAt,
			&r.Task, &r.Provider, &r.Model, &contextJSON, &r.Reads,
			&r.UnitsIn, &r.UnitsOut, &r.CostMicros, &r.Outcome, &r.CardUsed); err != nil {
			return nil, fmt.Errorf("scan assistant activity: %w", err)
		}
		r.Context = json.RawMessage(contextJSON)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list assistant activity: %w", mapError(err))
	}
	return out, nil
}

func clampActivityLimit(limit int) int {
	return min(max(limit, activityMinLimit), activityMaxLimit)
}
