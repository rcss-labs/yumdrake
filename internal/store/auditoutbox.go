package store

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// ClaimDueAudit returns up to limit pending outbox rows of exactly kind (for
// example "audit:s3") whose NextAttemptAt is not after now and whose claim has
// run out or was never taken, lowest id first, and claims them for
// notificationLease in the same statement (FOR UPDATE SKIP LOCKED, as
// claimDue). Rows of other kinds are never returned. limit < 1 returns none.
func ClaimDueAudit(ctx context.Context, db DBTX, kind string, now time.Time, limit int) ([]Notification, error) {
	if limit < 1 {
		return []Notification{}, nil
	}
	now = dbTime(now)
	// A CTE, not "WHERE id IN (SELECT ... FOR UPDATE SKIP LOCKED)": with the
	// lock clause inside an IN subquery the UPDATE claimed more than limit rows.
	rows, err := db.Query(ctx,
		`WITH due AS (
		     SELECT n.id AS due_id FROM notifications n
		     WHERE n.state = 'pending' AND n.next_attempt_at <= $1
		       AND n.kind = $4
		       AND (n.claimed_until IS NULL OR n.claimed_until <= $1)
		     ORDER BY n.id LIMIT $2
		     FOR UPDATE SKIP LOCKED)
		 UPDATE notifications SET claimed_until = $3
		 FROM due
		 WHERE notifications.id = due.due_id
		   AND notifications.state = 'pending' AND (notifications.claimed_until IS NULL OR notifications.claimed_until <= $1)
		 RETURNING `+notificationColumns, now, limit, now.Add(notificationLease), kind)
	if err != nil {
		return nil, fmt.Errorf("claim audit deliveries: %w", mapError(err))
	}
	defer rows.Close()
	claimed := []Notification{}
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, fmt.Errorf("claim audit deliveries: %w", mapError(err))
		}
		claimed = append(claimed, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim audit deliveries: %w", mapError(err))
	}
	sort.Slice(claimed, func(i, j int) bool { return claimed[i].ID < claimed[j].ID }) // RETURNING has no order
	return claimed, nil
}
