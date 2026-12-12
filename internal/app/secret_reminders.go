package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// secretRemindersEvery is how often due rotation reminders are looked for. A
// reminder is a day-granular thing, so this only bounds how late it can be.
const secretRemindersEvery = 15 * time.Minute

// secretRemindersLoop sends the due secret rotation reminders once at start
// and then every secretRemindersEvery until ctx ends. A failed round is logged
// and the next one tries again.
func secretRemindersLoop(ctx context.Context, pool *pgxpool.Pool, publicURL string, log *slog.Logger) {
}

// sendSecretReminders claims the reminders due at now and queues one Slack
// message for each, in one transaction, and returns how many it queued.
func sendSecretReminders(ctx context.Context, pool *pgxpool.Pool, publicURL string, now time.Time) (int, error) {
	return 0, nil
}
