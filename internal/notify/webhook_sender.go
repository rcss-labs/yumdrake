package notify

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	// webhookBatch is how many calls one claim takes: the claim lasts two
	// minutes and a call may take its 10 second timeout, so a batch is worked
	// off in a few waves of webhookConcurrency.
	webhookBatch       = 8
	webhookConcurrency = 4
)

// expiredWebhookReason is the error recorded on a webhook call that waited too long.
const expiredWebhookReason = "not delivered in time"

// deliverWebhookRound delivers due webhook calls and logs what happened. A
// failed round is logged only: a webhook never stops the Slack round or the run.
func (s *Sender) deliverWebhookRound(ctx context.Context) {
	sent, retried, failed, err := s.DeliverDueWebhooks(ctx)
	switch {
	case err != nil && ctx.Err() == nil:
		s.log.Error("webhook delivery failed", "error", err.Error())
	case sent+retried+failed > 0:
		s.log.Info("webhooks delivered", "sent", sent, "retried", retried, "failed", failed)
	}
}

// DeliverDueWebhooks claims the webhook calls that are due and sends them, until
// none are left that are due. They use the outbox of the Slack messages, with
// the same attempts and back-off, but are claimed on their own: Slack being
// down, or this webhook being dead, delays nothing else. A call still pending
// after 24 hours is given up. Without webhooks configured it does nothing.
func (s *Sender) DeliverDueWebhooks(ctx context.Context) (sent, retried, failed int, err error) {
	if s.hooks == nil {
		return 0, 0, 0, nil
	}
	if expired, err := store.ExpireStaleWebhooks(ctx, s.pool, s.now().Add(-maxPendingAge), s.now(), expiredWebhookReason); err != nil {
		return 0, 0, 0, err
	} else if expired > 0 {
		s.log.Warn("webhook calls expired", "count", expired)
		failed += expired
	}
	for range maxRoundsPerDelivery {
		due, err := store.ClaimDueWebhooks(ctx, s.pool, s.now(), webhookBatch)
		if err != nil {
			return sent, retried, failed, err
		}
		if len(due) == 0 {
			return sent, retried, failed, nil
		}
		// A few calls at once, so one host that hangs holds back only its own call.
		// A batch never holds two rows of one run, so the order per run is kept.
		var (
			wg       sync.WaitGroup
			mu       sync.Mutex
			firstErr error
		)
		gate := make(chan struct{}, webhookConcurrency)
		for _, n := range due {
			gate <- struct{}{}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-gate }()
				result, err := s.deliverWebhook(ctx, n)
				mu.Lock()
				defer mu.Unlock()
				if err != nil && firstErr == nil {
					firstErr = err
				}
				switch result {
				case deliveryResultSent:
					sent++
				case deliveryResultRetry:
					retried++
				case deliveryResultFailed:
					failed++
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return sent, retried, failed, firstErr
		}
	}
	return sent, retried, failed, nil
}

// deliverWebhook sends one claimed call and records the result. It returns an
// error only when ctx ended (the call is released first) or the database failed.
func (s *Sender) deliverWebhook(ctx context.Context, n store.Notification) (deliveryResult, error) {
	var row webhookRow
	if err := json.Unmarshal(n.Payload, &row); err != nil || len(row.Body) == 0 {
		s.log.Warn("webhook given up: its stored payload cannot be read", "id", n.ID, "run_id", n.RunID)
		return s.record(ctx, n, store.MarkNotificationRetry(ctx, s.pool, n.ID, codeUnreachable, s.now(), true), deliveryResultFailed)
	}
	sendErr := s.hooks.Send(ctx, n.Channel, row.SecretName, row.Body)
	if sendErr == nil {
		// The call happened, so the sent mark is written even if shutdown began during it.
		markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownWriteTimeout)
		defer cancel()
		return s.record(markCtx, n, store.MarkNotificationSent(markCtx, s.pool, n.ID, s.now()), deliveryResultSent)
	}
	if ctx.Err() != nil {
		s.release([]store.Notification{n}) // shutdown: the result is unknown; give the call back as it was
		return deliveryResultStale, ctx.Err()
	}
	code, detail, permanent := codeUnreachable, sendErr.Error(), false
	var failure *WebhookError
	if errors.As(sendErr, &failure) {
		code, detail, permanent = failure.Code, failure.Detail, failure.Permanent
	}
	attempt := n.Attempts + 1
	// The cause goes to the log only; the outbox keeps the short code that people see.
	s.log.Warn("webhook call failed", "id", n.ID, "run_id", n.RunID, "kind", n.Kind, "attempt", attempt, "code", code, "cause", detail)
	if permanent || attempt >= maxAttempts {
		return s.record(ctx, n, store.MarkNotificationRetry(ctx, s.pool, n.ID, code, s.now(), true), deliveryResultFailed)
	}
	return s.record(ctx, n, store.MarkNotificationRetry(ctx, s.pool, n.ID, code, s.now().Add(backoff(attempt)), false), deliveryResultRetry)
}
