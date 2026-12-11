package store

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

// cardUsableWindow is how long a proposed card can be confirmed.
const cardUsableWindow = 24 * time.Hour

var assistantCardIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// InsertAssistantCard stores an action the assistant proposed.
func InsertAssistantCard(ctx context.Context, db DBTX, c AssistantCard) error {
	if _, err := db.Exec(ctx, `INSERT INTO assistant_cards (id, request_id, user_id, kind, run_id, job_id, params, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		c.ID, c.RequestID, c.UserID, c.Kind, c.RunID, c.JobID, c.Params, dbTime(c.CreatedAt)); err != nil {
		return fmt.Errorf("insert assistant card: %w", err)
	}
	return nil
}

// AssistantCardUsable reports whether the card exists, belongs to userID, has
// this kind, names this target (job_id for a run card, run_id otherwise), is
// unused and was created less than 24 hours before now. A malformed id is
// reported as not usable.
func AssistantCardUsable(ctx context.Context, db DBTX, id string, userID int64, kind string, runID, jobID *int64, now time.Time) (bool, error) {
	if !assistantCardIDPattern.MatchString(id) {
		return false, nil
	}
	var usable bool
	err := db.QueryRow(ctx, `SELECT EXISTS (
    SELECT 1 FROM assistant_cards
    WHERE id = $1 AND user_id = $2 AND kind = $3 AND used_at IS NULL AND created_at > $4
      AND ((kind = 'run' AND job_id = $5) OR (kind <> 'run' AND run_id = $6)))`,
		id, userID, kind, dbTime(now.Add(-cardUsableWindow)), jobID, runID).Scan(&usable)
	if err != nil {
		return false, fmt.Errorf("check assistant card: %w", err)
	}
	return usable, nil
}

// MarkAssistantCardUsed sets used_at, but only on a card not yet used.
func MarkAssistantCardUsed(ctx context.Context, db DBTX, id string, at time.Time) error {
	if _, err := db.Exec(ctx, `UPDATE assistant_cards SET used_at = $2 WHERE id = $1 AND used_at IS NULL`,
		id, dbTime(at)); err != nil {
		return fmt.Errorf("mark assistant card used: %w", err)
	}
	return nil
}

// PurgeAssistantCards deletes the cards created before the cutoff and returns
// how many it deleted.
func PurgeAssistantCards(ctx context.Context, db DBTX, createdBefore time.Time) (int64, error) {
	tag, err := db.Exec(ctx, `DELETE FROM assistant_cards WHERE created_at < $1`, dbTime(createdBefore))
	if err != nil {
		return 0, fmt.Errorf("purge assistant cards: %w", err)
	}
	return tag.RowsAffected(), nil
}
