//go:build integration

package notify

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeSink records the rows it is sent and answers with err.
type fakeSink struct {
	mu   sync.Mutex
	rows []MarkerRow
	err  error
}

func (s *fakeSink) Send(_ context.Context, row MarkerRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows = append(s.rows, row)
	return s.err
}

func (s *fakeSink) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

func (f *senderFixture) enqueueMarker(t *testing.T, runID int64, target string) {
	t.Helper()
	row := MarkerRow{Target: target, Marker: Marker{Service: "api", Environment: "prod-eu", JobID: "deploy-api", RunID: runID, At: f.clock.now()}}
	if err := EnqueueMarker(context.Background(), f.pool, row, f.clock.now()); err != nil {
		t.Fatalf("EnqueueMarker: %v", err)
	}
}

func (f *senderFixture) deliverMarkers(t *testing.T) (sent, retried, failed int) {
	t.Helper()
	sent, retried, failed, err := f.send.DeliverDueMarkers(context.Background())
	if err != nil {
		t.Fatalf("DeliverDueMarkers: %v", err)
	}
	return sent, retried, failed
}

func TestDeliverDueMarkersSendsToTheTargetSink(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	metric, dash := &fakeSink{}, &fakeSink{}
	f.send.WithMarkers(map[string]MarkerSink{MarkerTargetMetric: metric, MarkerTargetDashboard: dash})
	runID := f.runs.newRun(t)
	f.enqueueMarker(t, runID, MarkerTargetMetric)

	if sent, retried, failed := f.deliverMarkers(t); sent != 1 || retried != 0 || failed != 0 {
		t.Fatalf("DeliverDueMarkers = %d, %d, %d", sent, retried, failed)
	}
	if metric.count() != 1 || dash.count() != 0 {
		t.Fatalf("metric sink got %d, dashboard sink got %d", metric.count(), dash.count())
	}
	if metric.rows[0].Marker.RunID != runID {
		t.Errorf("row = %+v", metric.rows[0])
	}
	if rows := rowsOfRun(t, f.pool, runID); len(rows) != 1 || rows[0].State != "sent" || rows[0].Claimed {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestDeliverDueMarkersRetriesARetryableError(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	sink := &fakeSink{err: &MarkerError{Code: "HTTP 502", Detail: "bad gateway"}}
	f.send.WithMarkers(map[string]MarkerSink{MarkerTargetMetric: sink})
	runID := f.runs.newRun(t)
	f.enqueueMarker(t, runID, MarkerTargetMetric)

	if sent, retried, failed := f.deliverMarkers(t); sent != 0 || retried != 1 || failed != 0 {
		t.Fatalf("DeliverDueMarkers = %d, %d, %d", sent, retried, failed)
	}
	rows := rowsOfRun(t, f.pool, runID)
	if len(rows) != 1 || rows[0].State != "pending" || rows[0].Attempts != 1 || rows[0].LastError != "HTTP 502" {
		t.Fatalf("rows = %+v", rows)
	}
	if want := f.clock.now().Add(time.Minute); !rows[0].NextAttemptAt.Equal(want) {
		t.Errorf("next attempt = %v, want %v", rows[0].NextAttemptAt, want)
	}
	if _, retried, _ := f.deliverMarkers(t); retried != 0 || sink.count() != 1 {
		t.Errorf("a retry that is not due was tried (%d sends)", sink.count())
	}
}

func TestDeliverDueMarkersGivesUpAPermanentError(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	f.send.WithMarkers(map[string]MarkerSink{MarkerTargetMetric: &fakeSink{err: &MarkerError{Code: "refused", Permanent: true}}})
	runID := f.runs.newRun(t)
	f.enqueueMarker(t, runID, MarkerTargetMetric)

	if sent, retried, failed := f.deliverMarkers(t); sent != 0 || retried != 0 || failed != 1 {
		t.Fatalf("DeliverDueMarkers = %d, %d, %d", sent, retried, failed)
	}
	if rows := rowsOfRun(t, f.pool, runID); rows[0].State != "failed" || rows[0].LastError != "refused" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestDeliverDueMarkersGivesUpAfterMaxAttempts(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	sink := &fakeSink{err: &MarkerError{Code: "HTTP 500"}}
	f.send.WithMarkers(map[string]MarkerSink{MarkerTargetMetric: sink})
	runID := f.runs.newRun(t)
	f.enqueueMarker(t, runID, MarkerTargetMetric)

	for range maxAttempts - 1 {
		if _, retried, _ := f.deliverMarkers(t); retried != 1 {
			t.Fatalf("round retried %d, want 1", retried)
		}
		f.clock.advance(20 * time.Minute)
	}
	if _, _, failed := f.deliverMarkers(t); failed != 1 {
		t.Fatal("the last try did not give the marker up")
	}
	if sink.count() != maxAttempts {
		t.Errorf("sends = %d, want %d", sink.count(), maxAttempts)
	}
	if rows := rowsOfRun(t, f.pool, runID); rows[0].State != "failed" || rows[0].Attempts != maxAttempts {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestDeliverDueMarkersGivesUpAnUnknownTarget(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	f.send.WithMarkers(map[string]MarkerSink{MarkerTargetMetric: &fakeSink{}})
	runID := f.runs.newRun(t)
	f.enqueueMarker(t, runID, MarkerTargetCoralogix)

	if sent, retried, failed := f.deliverMarkers(t); sent != 0 || retried != 0 || failed != 1 {
		t.Fatalf("DeliverDueMarkers = %d, %d, %d", sent, retried, failed)
	}
	if rows := rowsOfRun(t, f.pool, runID); rows[0].State != "failed" || rows[0].LastError != "no sink for the target" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestDeliverDueMarkersWithoutSinksDoesNothing(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	runID := f.runs.newRun(t)
	f.enqueueMarker(t, runID, MarkerTargetMetric)

	if sent, retried, failed := f.deliverMarkers(t); sent+retried+failed != 0 {
		t.Fatalf("DeliverDueMarkers = %d, %d, %d", sent, retried, failed)
	}
	if rows := rowsOfRun(t, f.pool, runID); rows[0].State != "pending" || rows[0].Attempts != 0 || rows[0].Claimed {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestSlackRoundLeavesMarkersAlone(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	runID := f.runs.newRun(t)
	f.enqueueMarker(t, runID, MarkerTargetMetric)

	if sent, retried, failed := f.deliver(t); sent+retried+failed != 0 {
		t.Fatalf("DeliverDue = %d, %d, %d", sent, retried, failed)
	}
	if f.slack.count() != 0 {
		t.Fatalf("a marker was posted to Slack: %v", f.slack.texts())
	}
	if rows := rowsOfRun(t, f.pool, runID); rows[0].State != "pending" || rows[0].Attempts != 0 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestDeliverDueMarkersExpiresOldMarkers(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	sink := &fakeSink{}
	f.send.WithMarkers(map[string]MarkerSink{MarkerTargetMetric: sink})
	runID := f.runs.newRun(t)
	created := f.clock.now().Add(-25 * time.Hour)
	row := MarkerRow{Target: MarkerTargetMetric, Marker: Marker{Service: "api", Environment: "prod-eu", JobID: "deploy-api", RunID: runID, At: created}}
	if err := EnqueueMarker(context.Background(), f.pool, row, created); err != nil {
		t.Fatalf("EnqueueMarker: %v", err)
	}

	if sent, retried, failed := f.deliverMarkers(t); sent != 0 || retried != 0 || failed != 1 {
		t.Fatalf("DeliverDueMarkers = %d, %d, %d", sent, retried, failed)
	}
	if sink.count() != 0 {
		t.Errorf("an expired marker was sent %d times", sink.count())
	}
	if rows := rowsOfRun(t, f.pool, runID); len(rows) != 1 || rows[0].State != "failed" || rows[0].LastError != "not delivered in time" {
		t.Fatalf("rows = %+v", rows)
	}
}

// cancellingSink ends the sender's context while it sends, as a shutdown does,
// and answers with an error.
type cancellingSink struct{ cancel context.CancelFunc }

func (s cancellingSink) Send(context.Context, MarkerRow) error {
	s.cancel()
	return errors.New("connection reset")
}

func TestDeliverDueMarkersReleasesOnShutdown(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.send.WithMarkers(map[string]MarkerSink{MarkerTargetMetric: cancellingSink{cancel: cancel}})
	runID := f.runs.newRun(t)
	f.enqueueMarker(t, runID, MarkerTargetMetric)

	if _, _, _, err := f.send.DeliverDueMarkers(ctx); err == nil {
		t.Fatal("DeliverDueMarkers returned no error after the context ended")
	}
	rows := rowsOfRun(t, f.pool, runID)
	if len(rows) != 1 || rows[0].State != "pending" || rows[0].Attempts != 0 || rows[0].Claimed {
		t.Fatalf("rows = %+v, want the marker handed back untouched", rows)
	}
}

func TestRunDeliversMarkers(t *testing.T) {
	t.Parallel()
	f := newSenderFixture(t)
	sink := &fakeSink{}
	f.send.WithMarkers(map[string]MarkerSink{MarkerTargetMetric: sink})
	runID := f.runs.newRun(t)
	f.enqueueMarker(t, runID, MarkerTargetMetric)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.send.Run(ctx, 10*time.Millisecond)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for sink.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the context ended")
	}
	if sink.count() != 1 {
		t.Fatalf("the marker was sent %d times, want once", sink.count())
	}
	if rows := rowsOfRun(t, f.pool, runID); len(rows) != 1 || rows[0].State != "sent" {
		t.Fatalf("rows = %+v", rows)
	}
}
