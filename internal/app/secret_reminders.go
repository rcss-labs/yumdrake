package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// secretRemindersEvery is how often due rotation reminders are looked for. A
// reminder is a day-granular thing, so this only bounds how late it can be.
const secretRemindersEvery = 15 * time.Minute

// secretRemindersLoop sends the due secret rotation reminders once at start
// and then every secretRemindersEvery until ctx ends. A failed round is logged
// and the next one tries again.
func secretRemindersLoop(ctx context.Context, pool *pgxpool.Pool, publicURL string, log *slog.Logger) {
	round := func(now time.Time) {
		count, err := sendSecretReminders(ctx, pool, publicURL, now)
		if err != nil {
			if ctx.Err() == nil {
				log.Error("secret reminders failed", "error", err.Error())
			}
			return
		}
		if count > 0 {
			log.Info("secret reminders queued", "count", count)
		}
	}
	round(time.Now())
	ticker := time.NewTicker(secretRemindersEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			round(now)
		}
	}
}

// sendSecretReminders claims the reminders due at now and queues one Slack
// message for each, in one transaction, and returns how many it queued.
func sendSecretReminders(ctx context.Context, pool *pgxpool.Pool, publicURL string, now time.Time) (int, error) {
	count := 0
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		reminders, err := store.ClaimSecretReminders(ctx, tx, now)
		if err != nil {
			return err
		}
		for _, r := range reminders {
			if err := notify.EnqueueSecretReminder(ctx, tx, r, publicURL, now); err != nil {
				return err
			}
		}
		count = len(reminders)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}
