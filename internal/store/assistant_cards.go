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

// ClaimAssistantCard marks the card used, in one statement, and reports whether
// this call got it. It claims only a card that exists, belongs to userID, has
// this kind, names this target, is unused and was created less than 24 hours
// before now; so of two concurrent claims exactly one wins. The target is the
// job and the environment in the card's params for a run card, the run
// otherwise. A malformed id is reported as not claimed. When the action then
// fails, ReleaseAssistantCard gives the card back.
func ClaimAssistantCard(ctx context.Context, db DBTX, id string, userID int64, kind string, runID, jobID *int64, environment string, now time.Time) (bool, error) {
	if !assistantCardIDPattern.MatchString(id) {
		return false, nil
	}
	tag, err := db.Exec(ctx, `UPDATE assistant_cards SET used_at = $1
WHERE id = $2 AND user_id = $3 AND kind = $4 AND used_at IS NULL AND created_at > $5
  AND ((kind = 'run' AND job_id = $6 AND params->>'environment' = $7) OR (kind <> 'run' AND run_id = $8))`,
		dbTime(now), id, userID, kind, dbTime(now.Add(-cardUsableWindow)), jobID, environment, runID)
	if err != nil {
		return false, fmt.Errorf("claim assistant card: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// MarkAssistantCardOpened records that the card's owner opened it to review it. The first opening wins; later ones
// change nothing. A card that does not exist or is another person's is ErrNotFound.
func MarkAssistantCardOpened(ctx context.Context, db DBTX, id string, userID int64, now time.Time) error {
	if !assistantCardIDPattern.MatchString(id) {
		return ErrNotFound
	}
	tag, err := db.Exec(ctx, `UPDATE assistant_cards SET opened_at = COALESCE(opened_at, $3) WHERE id = $1 AND user_id = $2`,
		id, userID, dbTime(now))
	if err != nil {
		return fmt.Errorf("mark assistant card opened: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ReleaseAssistantCard undoes ClaimAssistantCard made at claimedAt, so a person
// whose action failed can confirm the same card again.
func ReleaseAssistantCard(ctx context.Context, db DBTX, id string, claimedAt time.Time) error {
	if _, err := db.Exec(ctx, `UPDATE assistant_cards SET used_at = NULL WHERE id = $1 AND used_at = $2`,
		id, dbTime(claimedAt)); err != nil {
		return fmt.Errorf("release assistant card: %w", err)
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
