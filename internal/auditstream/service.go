package auditstream

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	// maxDeliveryRounds bounds one DeliverDue call so a target that keeps
	// accepting cannot hold its goroutine in one call forever.
	maxDeliveryRounds = 200
	// writeTimeout bounds an outbox write made after ctx ended.
	writeTimeout = 5 * time.Second

	maxBackoff = 15 * time.Minute

	codeUnreadablePayload = "unreadable payload"
)

type storeOutbox struct{ pool *pgxpool.Pool }

// StoreOutbox is the Outbox over the notifications table in pool.
func StoreOutbox(pool *pgxpool.Pool) Outbox { return storeOutbox{pool: pool} }

func (o storeOutbox) Claim(ctx context.Context, kind string, now time.Time, limit int) ([]store.Notification, error) {
	return store.ClaimDueAudit(ctx, o.pool, kind, now, limit)
}

func (o storeOutbox) MarkSent(ctx context.Context, id int64, at time.Time) error {
	return store.MarkNotificationSent(ctx, o.pool, id, at)
}

func (o storeOutbox) MarkRetry(ctx context.Context, id int64, code string, next time.Time) error {
	return store.MarkNotificationRetry(ctx, o.pool, id, code, next, false)
}

func (o storeOutbox) MarkFailed(ctx context.Context, id int64, code string, at time.Time) error {
	return store.MarkNotificationRetry(ctx, o.pool, id, code, at, true)
}

func (o storeOutbox) Release(ctx context.Context, id int64, next time.Time) error {
	return store.DeferNotification(ctx, o.pool, id, next)
}

// Service seals audit events and delivers them to the targets.
type Service struct {
	outbox  Outbox
	seal    Sealer
	targets []Target
	now     func() time.Time
	log     *slog.Logger
	// deliverTimeout bounds one Deliver call. It must stay under the outbox
	// claim lease, or another orchestrator re-claims the rows mid-delivery.
	deliverTimeout time.Duration
}

// NewService builds a Service. A nil now means time.Now; a nil log discards.
// targets may be empty: the Service then only seals.
func NewService(outbox Outbox, seal Sealer, targets []Target, now func() time.Time, log *slog.Logger) *Service {
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{outbox: outbox, seal: seal, targets: targets, now: now, log: log, deliverTimeout: 90 * time.Second}
}

// Run seals and delivers every interval until ctx ends. One goroutine seals
// and one per target delivers, so a slow target delays nothing else. Errors are
// logged. Run returns once ctx has ended and every goroutine has stopped.
func (s *Service) Run(ctx context.Context, every time.Duration) {
	var wg sync.WaitGroup
	loop := func(work func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(every)
			defer ticker.Stop()
			for {
				if ctx.Err() != nil {
					return
				}
				work()
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	}
	loop(func() {
		if _, err := s.SealAll(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("audit sealing failed", "err", err)
		}
	})
	for _, t := range s.targets {
		loop(func() {
			if _, _, err := s.DeliverDue(ctx, t); err != nil && ctx.Err() == nil {
				s.log.Warn("audit delivery failed", "target", t.Name(), "err", err)
			}
		})
	}
	wg.Wait()
}

// SealAll calls the sealer until it seals fewer than audit.SealBatch events or
// fails, and returns the total sealed.
func (s *Service) SealAll(ctx context.Context) (int, error) {
	total := 0
	for {
		n, err := s.seal(ctx, s.now())
		total += n
		if err != nil {
			return total, err
		}
		if n < audit.SealBatch {
			return total, nil
		}
	}
}

// DeliverDue delivers the due rows of t until none are due. A failed batch is
// scheduled again with Backoff and ends the call, so a dead target is not
// hammered. A row is never given up, except one whose payload cannot be read.
func (s *Service) DeliverDue(ctx context.Context, t Target) (sent, retried int, err error) {
	kind := store.KindAuditPrefix + t.Name()
	for round := 0; round < maxDeliveryRounds; round++ {
		rows, err := s.outbox.Claim(ctx, kind, s.now(), t.BatchSize())
		if err != nil {
			return sent, retried, err
		}
		if len(rows) == 0 {
			return sent, retried, nil
		}
		readable, events := s.parse(ctx, rows)
		if len(events) == 0 {
			continue
		}
		dctx, dcancel := context.WithTimeout(ctx, s.deliverTimeout)
		derr := t.Deliver(dctx, events)
		dcancel()
		if derr != nil {
			// Shutdown is judged on the parent ctx: a timed-out delivery is a retry.
			if ctx.Err() != nil {
				s.release(readable)
				return sent, retried, ctx.Err()
			}
			s.log.Warn("audit delivery failed; will retry", "target", t.Name(), "code", ErrorCode(derr),
				"attempt", readable[0].Attempts+1, "err", derr)
			retried += s.retry(ctx, readable, ErrorCode(derr))
			return sent, retried, nil
		}
		// The call happened, so the sent marks are written even if shutdown began during it.
		markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
		for _, r := range readable {
			if merr := s.outbox.MarkSent(markCtx, r.ID, s.now()); merr != nil {
				s.log.Error("audit delivery sent but not recorded", "target", t.Name(), "id", r.ID, "err", merr)
				continue
			}
			sent++
		}
		cancel()
	}
	return sent, retried, nil
}

// parse decodes the payloads and marks the unreadable rows failed. It returns
// the readable rows and their events, in the same order.
func (s *Service) parse(ctx context.Context, rows []store.Notification) ([]store.Notification, []audit.ChainedEvent) {
	readable := make([]store.Notification, 0, len(rows))
	events := make([]audit.ChainedEvent, 0, len(rows))
	for _, r := range rows {
		var e audit.ChainedEvent
		if err := json.Unmarshal(r.Payload, &e); err != nil {
			s.log.Error("audit outbox row given up: its payload cannot be read", "id", r.ID)
			wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
			if merr := s.outbox.MarkFailed(wctx, r.ID, codeUnreadablePayload, s.now()); merr != nil {
				s.log.Error("audit outbox row not marked failed", "id", r.ID, "err", merr)
			}
			cancel()
			continue
		}
		readable = append(readable, r)
		events = append(events, e)
	}
	return readable, events
}

// retry schedules every row again and returns how many it scheduled.
func (s *Service) retry(ctx context.Context, rows []store.Notification, code string) int {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	n := 0
	for _, r := range rows {
		next := s.now().Add(Backoff(r.Attempts + 1))
		if err := s.outbox.MarkRetry(wctx, r.ID, code, next); err != nil {
			s.log.Error("audit outbox row not rescheduled", "id", r.ID, "err", err)
			continue
		}
		n++
	}
	return n
}

// release gives claimed rows back as they were: shutdown ended the call, so
// its result is unknown and no attempt is used.
func (s *Service) release(rows []store.Notification) {
	wctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	for _, r := range rows {
		if err := s.outbox.Release(wctx, r.ID, r.NextAttemptAt); err != nil {
			s.log.Error("audit outbox row not released", "id", r.ID, "err", err)
		}
	}
}

// Backoff is the wait after the n-th failed attempt (n >= 1): one minute,
// doubling, at most fifteen.
func Backoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	if n > 5 {
		return maxBackoff
	}
	return min(time.Minute<<(n-1), maxBackoff)
}
