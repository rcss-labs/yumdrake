package notify

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// markerBatch is how many markers one claim takes. They are sent one after the
// other: a marker call is short and the claim lasts two minutes.
const markerBatch = 8

const (
	// expiredMarkerReason is the error recorded on a marker that waited too long.
	expiredMarkerReason = "not delivered in time"
	codeBadMarker       = "bad marker"
	codeNoMarkerSink    = "no sink for the target"
	codeMarkerFailed    = "could not deliver"
)

// WithMarkers makes the sender deliver the deploy markers of the outbox too,
// each to the sink of its target. Nil or empty means markers are not
// delivered. It returns s.
func (s *Sender) WithMarkers(sinks map[string]MarkerSink) *Sender {
	s.markers = sinks
	return s
}

// deliverMarkerRound delivers due markers and logs what happened. A failed
// round is logged only: a marker never stops the Slack round or the run.
func (s *Sender) deliverMarkerRound(ctx context.Context) {
	sent, retried, failed, err := s.DeliverDueMarkers(ctx)
	switch {
	case err != nil && ctx.Err() == nil:
		s.log.Error("marker delivery failed", "error", err.Error())
	case sent+retried+failed > 0:
		s.log.Info("markers delivered", "sent", sent, "retried", retried, "failed", failed)
	}
}

// DeliverDueMarkers claims the deploy markers that are due and sends each to
// its target's sink, until none are left that are due. Markers use the outbox
// of the Slack messages, with the same attempts and back-off, but are a queue
// of their own with no order. A marker still pending after 24 hours is given
// up. Without sinks it does nothing. It only updates the notifications row:
// a marker never touches the run.
func (s *Sender) DeliverDueMarkers(ctx context.Context) (sent, retried, failed int, err error) {
	if len(s.markers) == 0 {
		return 0, 0, 0, nil
	}
	if expired, err := store.ExpireStaleMarkers(ctx, s.pool, s.now().Add(-maxPendingAge), s.now(), expiredMarkerReason); err != nil {
		return 0, 0, 0, err
	} else if expired > 0 {
		s.log.Warn("markers expired", "count", expired)
		failed += expired
	}
	for range maxRoundsPerDelivery {
		claimedAt := s.now()
		due, err := store.ClaimDueMarkers(ctx, s.pool, claimedAt, markerBatch)
		if err != nil {
			return sent, retried, failed, err
		}
		if len(due) == 0 {
			return sent, retried, failed, nil
		}
		for i, n := range due {
			if s.now().Sub(claimedAt) >= claimPostingBudget {
				s.release(due[i:]) // the lease may soon run out; hand the rest back
				return sent, retried, failed, nil
			}
			result, err := s.deliverMarker(ctx, n)
			if err != nil {
				s.release(due[i+1:])
				return sent, retried, failed, err
			}
			switch result {
			case deliveryResultSent:
				sent++
			case deliveryResultRetry:
				retried++
			case deliveryResultFailed:
				failed++
			}
		}
	}
	return sent, retried, failed, nil
}

// deliverMarker sends one claimed marker and records the result. It returns an
// error only when ctx ended (the marker is released first) or the database failed.
func (s *Sender) deliverMarker(ctx context.Context, n store.Notification) (deliveryResult, error) {
	var row MarkerRow
	if err := json.Unmarshal(n.Payload, &row); err != nil || row.Target == "" {
		s.log.Warn("marker given up: its stored payload cannot be read", "id", n.ID, "run_id", n.RunID)
		return s.record(ctx, n, store.MarkNotificationRetry(ctx, s.pool, n.ID, codeBadMarker, s.now(), true), deliveryResultFailed)
	}
	sink := s.markers[row.Target]
	if sink == nil {
		s.log.Warn("marker given up: no sink for its target", "id", n.ID, "run_id", n.RunID, "kind", n.Kind)
		return s.record(ctx, n, store.MarkNotificationRetry(ctx, s.pool, n.ID, codeNoMarkerSink, s.now(), true), deliveryResultFailed)
	}
	sendErr := sink.Send(ctx, row)
	if sendErr == nil {
		// The marker arrived, so the sent mark is written even if shutdown began during it.
		markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownWriteTimeout)
		defer cancel()
		return s.record(markCtx, n, store.MarkNotificationSent(markCtx, s.pool, n.ID, s.now()), deliveryResultSent)
	}
	if ctx.Err() != nil {
		s.release([]store.Notification{n}) // shutdown: the result is unknown; give the marker back as it was
		return deliveryResultStale, ctx.Err()
	}
	code, detail, permanent := codeMarkerFailed, sendErr.Error(), false
	var failure *MarkerError
	if errors.As(sendErr, &failure) {
		code, detail, permanent = failure.Code, failure.Detail, failure.Permanent
	}
	attempt := n.Attempts + 1
	// The cause goes to the log only; the outbox keeps the short code that people see.
	s.log.Warn("marker failed", "id", n.ID, "run_id", n.RunID, "kind", n.Kind, "attempt", attempt, "code", code, "cause", detail)
	if permanent || attempt >= maxAttempts {
		return s.record(ctx, n, store.MarkNotificationRetry(ctx, s.pool, n.ID, code, s.now(), true), deliveryResultFailed)
	}
	return s.record(ctx, n, store.MarkNotificationRetry(ctx, s.pool, n.ID, code, s.now().Add(backoff(attempt)), false), deliveryResultRetry)
}
