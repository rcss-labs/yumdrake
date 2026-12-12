package auditstream

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// StoreOutbox is the Outbox over the notifications table in pool.
func StoreOutbox(pool *pgxpool.Pool) Outbox {
	panic("not implemented")
}

// Service seals audit events and delivers them to the targets.
type Service struct{}

// NewService builds a Service. A nil now means time.Now; a nil log discards.
// targets may be empty: the Service then only seals.
func NewService(outbox Outbox, seal Sealer, targets []Target, now func() time.Time, log *slog.Logger) *Service {
	return &Service{}
}

// Run seals and delivers every interval until ctx ends; see the task T6 in the
// plan for the exact behaviour.
func (s *Service) Run(ctx context.Context, every time.Duration) {}

// SealAll calls the sealer until it seals fewer than audit.SealBatch events or
// fails, and returns the total sealed.
func (s *Service) SealAll(ctx context.Context) (int, error) { return 0, nil }

// DeliverDue delivers the due rows of t until none are due.
func (s *Service) DeliverDue(ctx context.Context, t Target) (sent, retried int, err error) {
	return 0, 0, nil
}

// Backoff is the wait after the n-th failed attempt (n >= 1): one minute,
// doubling, at most fifteen.
func Backoff(n int) time.Duration { return 0 }
