package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// assistantSweepEvery is how often the orchestrator sweeps what assistant
// turns leave behind.
const assistantSweepEvery = time.Hour

// assistantPricesEvery is how often the orchestrator checks whether the assistant's model prices are due for a
// lookup (they are looked up when a day old, or when a model has none).
const assistantPricesEvery = time.Hour

// assistantSweep closes the requests a turn left open, then deletes what has
// outlived its retention: expired assistant tokens, cards older than a day and
// requests older than 400 days. The order matters: requests close before they
// are purged, and tokens go before the requests they point at.
func assistantSweep(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	if _, err := store.CloseStaleAssistantRequests(ctx, pool, now.Add(-10*time.Minute), now); err != nil {
		return err
	}
	if _, err := store.PurgeAssistantTokens(ctx, pool, now.Add(-24*time.Hour)); err != nil {
		return err
	}
	if _, err := store.PurgeAssistantCards(ctx, pool, now.Add(-24*time.Hour)); err != nil {
		return err
	}
	_, err := store.PurgeAssistantRequests(ctx, pool, now.Add(-400*24*time.Hour))
	return err
}

// assistantSweepLoop runs assistantSweep every assistantSweepEvery until ctx
// ends. A failed round is logged and the next one tries again.
func assistantSweepLoop(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) {
	ticker := time.NewTicker(assistantSweepEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if err := assistantSweep(ctx, pool, now); err != nil && ctx.Err() == nil {
				log.Error("assistant sweep failed", "error", err.Error())
			}
		}
	}
}
