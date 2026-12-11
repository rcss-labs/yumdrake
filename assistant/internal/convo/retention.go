package convo

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// retentionLockKey is the advisory lock that keeps one instance sweeping at a time.
const retentionLockKey = 727001

// RunRetention deletes conversations older than retention at start and then every
// interval. It returns when ctx ends. It logs counts only, never conversation contents.
func RunRetention(ctx context.Context, pool *pgxpool.Pool, store Store, retention, every time.Duration, now func() time.Time, log *slog.Logger) {
	sweep := func() {
		deleted, ran, err := sweepOnce(ctx, pool, store, now().Add(-retention))
		switch {
		case err != nil:
			log.ErrorContext(ctx, "conversation retention sweep failed", "error", err)
		case !ran:
			log.DebugContext(ctx, "conversation retention sweep skipped, another instance holds the lock")
		default:
			log.InfoContext(ctx, "conversation retention sweep finished", "deleted", deleted)
		}
	}

	sweep()
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep()
		}
	}
}

// sweepOnce deletes conversations updated before cutoff while holding the retention lock.
// ran is false when another session holds the lock; nothing is deleted then.
func sweepOnce(ctx context.Context, pool *pgxpool.Pool, store Store, cutoff time.Time) (deleted int64, ran bool, err error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("acquire retention connection: %w", err)
	}
	defer conn.Release()

	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, retentionLockKey).Scan(&locked); err != nil {
		return 0, false, fmt.Errorf("try retention lock: %w", err)
	}
	if !locked {
		return 0, false, nil
	}

	deleted, deleteErr := store.DeleteOlderThan(ctx, cutoff)
	if _, unlockErr := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, retentionLockKey); unlockErr != nil {
		return 0, true, errors.Join(deleteErr, fmt.Errorf("release retention lock: %w", unlockErr))
	}
	if deleteErr != nil {
		return 0, true, deleteErr
	}
	return deleted, true, nil
}
