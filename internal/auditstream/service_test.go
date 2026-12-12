package auditstream

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/store"
)

var testNow = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

// fakeOutbox keeps rows in memory. Claim returns the pending rows of a kind
// that are due and not yet claimed, lowest id first.
type fakeOutbox struct {
	mu       sync.Mutex
	rows     map[int64]*store.Notification
	claimed  map[int64]bool
	sent     []int64
	retried  map[int64]time.Time
	codes    map[int64]string
	failed   map[int64]string
	released map[int64]time.Time
}

func newFakeOutbox(rows ...store.Notification) *fakeOutbox {
	o := &fakeOutbox{
		rows: map[int64]*store.Notification{}, claimed: map[int64]bool{},
		retried: map[int64]time.Time{}, codes: map[int64]string{},
		failed: map[int64]string{}, released: map[int64]time.Time{},
	}
	for i := range rows {
		r := rows[i]
		o.rows[r.ID] = &r
	}
	return o
}

func (o *fakeOutbox) Claim(_ context.Context, kind string, now time.Time, limit int) ([]store.Notification, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []store.Notification
	for id := int64(1); id <= int64(len(o.rows))+100 && len(out) < limit; id++ {
		r, ok := o.rows[id]
		if !ok || r.Kind != kind || r.State != "pending" || o.claimed[id] || r.NextAttemptAt.After(now) {
			continue
		}
		o.claimed[id] = true
		out = append(out, *r)
	}
	return out, nil
}

func (o *fakeOutbox) MarkSent(_ context.Context, id int64, _ time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.rows[id].State = "sent"
	o.sent = append(o.sent, id)
	return nil
}

func (o *fakeOutbox) MarkRetry(_ context.Context, id int64, code string, next time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.rows[id].NextAttemptAt = next
	o.rows[id].Attempts++
	o.claimed[id] = false
	o.retried[id] = next
	o.codes[id] = code
	return nil
}

func (o *fakeOutbox) MarkFailed(_ context.Context, id int64, code string, _ time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.rows[id].State = "failed"
	o.failed[id] = code
	return nil
}

func (o *fakeOutbox) Release(_ context.Context, id int64, next time.Time) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.claimed[id] = false
	o.released[id] = next
	return nil
}

func eventRow(t *testing.T, id int64, kind string, attempts int) store.Notification {
	t.Helper()
	payload, err := json.Marshal(audit.ChainedEvent{Seq: id, ID: id, Action: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return store.Notification{ID: id, Kind: kind, Payload: payload, State: "pending", Attempts: attempts, NextAttemptAt: testNow.Add(-time.Hour)}
}

type fakeTarget struct {
	name    string
	batch   int
	mu      sync.Mutex
	calls   [][]audit.ChainedEvent
	deliver func(ctx context.Context, events []audit.ChainedEvent) error
}

func (f *fakeTarget) Name() string   { return f.name }
func (f *fakeTarget) BatchSize() int { return f.batch }
func (f *fakeTarget) Deliver(ctx context.Context, events []audit.ChainedEvent) error {
	f.mu.Lock()
	f.calls = append(f.calls, events)
	f.mu.Unlock()
	if f.deliver != nil {
		return f.deliver(ctx, events)
	}
	return nil
}
func (f *fakeTarget) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func newTestService(o Outbox, seal Sealer, targets ...Target) *Service {
	return NewService(o, seal, targets, func() time.Time { return testNow }, nil)
}

func TestBackoff(t *testing.T) {
	want := map[int]time.Duration{0: time.Minute, 1: time.Minute, 2: 2 * time.Minute, 3: 4 * time.Minute, 4: 8 * time.Minute, 5: 15 * time.Minute, 6: 15 * time.Minute, 50: 15 * time.Minute, 1000: 15 * time.Minute}
	for n, d := range want {
		if got := Backoff(n); got != d {
			t.Errorf("Backoff(%d) = %v, want %v", n, got, d)
		}
	}
}

func TestDeliverDueSendsAndMarksSent(t *testing.T) {
	kind := store.KindAuditPrefix + TargetS3
	o := newFakeOutbox(eventRow(t, 1, kind, 0), eventRow(t, 2, kind, 0), eventRow(t, 3, kind, 0))
	tgt := &fakeTarget{name: TargetS3, batch: 2}
	sent, retried, err := newTestService(o, nil, tgt).DeliverDue(context.Background(), tgt)
	if err != nil || sent != 3 || retried != 0 {
		t.Fatalf("got sent=%d retried=%d err=%v", sent, retried, err)
	}
	if tgt.callCount() != 2 {
		t.Fatalf("Deliver called %d times, want 2", tgt.callCount())
	}
	if len(o.sent) != 3 {
		t.Fatalf("marked sent: %v", o.sent)
	}
}

func TestDeliverDueRetriesTheWholeBatchWithBackoff(t *testing.T) {
	kind := store.KindAuditPrefix + TargetWebhook
	o := newFakeOutbox(eventRow(t, 1, kind, 0), eventRow(t, 2, kind, 3), eventRow(t, 3, kind, 0))
	tgt := &fakeTarget{name: TargetWebhook, batch: 2, deliver: func(context.Context, []audit.ChainedEvent) error {
		return &DeliveryError{Code: "HTTP 503", Err: errors.New("boom")}
	}}
	sent, retried, err := newTestService(o, nil, tgt).DeliverDue(context.Background(), tgt)
	if err != nil || sent != 0 || retried != 2 {
		t.Fatalf("got sent=%d retried=%d err=%v", sent, retried, err)
	}
	if tgt.callCount() != 1 {
		t.Fatalf("Deliver called %d times, want 1 (stop after the first failed batch)", tgt.callCount())
	}
	if got := o.retried[1]; !got.Equal(testNow.Add(time.Minute)) {
		t.Errorf("row 1 next = %v, want now+1m", got)
	}
	if got := o.retried[2]; !got.Equal(testNow.Add(8 * time.Minute)) {
		t.Errorf("row 2 next = %v, want now+8m", got)
	}
	if o.codes[1] != "HTTP 503" || o.codes[2] != "HTTP 503" {
		t.Errorf("codes = %v", o.codes)
	}
	if len(o.failed) != 0 {
		t.Errorf("rows marked failed: %v", o.failed)
	}
}

func TestDeliverDueNeverGivesUp(t *testing.T) {
	kind := store.KindAuditPrefix + TargetS3
	o := newFakeOutbox(eventRow(t, 1, kind, 50))
	tgt := &fakeTarget{name: TargetS3, batch: 5, deliver: func(context.Context, []audit.ChainedEvent) error {
		return &DeliveryError{Code: "S3 AccessDenied"}
	}}
	if _, _, err := newTestService(o, nil, tgt).DeliverDue(context.Background(), tgt); err != nil {
		t.Fatal(err)
	}
	if len(o.failed) != 0 {
		t.Fatalf("a row at 50 attempts was marked failed: %v", o.failed)
	}
	if got := o.retried[1]; !got.Equal(testNow.Add(15 * time.Minute)) {
		t.Fatalf("next = %v, want now+15m", got)
	}
}

func TestDeliverDueMarksAnUnreadablePayloadFailedAndSendsTheRest(t *testing.T) {
	kind := store.KindAuditPrefix + TargetS3
	bad := eventRow(t, 2, kind, 0)
	bad.Payload = []byte("not json")
	o := newFakeOutbox(eventRow(t, 1, kind, 0), bad, eventRow(t, 3, kind, 0))
	tgt := &fakeTarget{name: TargetS3, batch: 5}
	sent, _, err := newTestService(o, nil, tgt).DeliverDue(context.Background(), tgt)
	if err != nil || sent != 2 {
		t.Fatalf("sent=%d err=%v", sent, err)
	}
	if o.failed[2] != "unreadable payload" {
		t.Fatalf("failed = %v", o.failed)
	}
	if len(tgt.calls) != 1 || len(tgt.calls[0]) != 2 {
		t.Fatalf("delivered %v", tgt.calls)
	}
}

func TestDeliverDueReleasesOnShutdown(t *testing.T) {
	kind := store.KindAuditPrefix + TargetS3
	o := newFakeOutbox(eventRow(t, 1, kind, 2), eventRow(t, 2, kind, 0))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tgt := &fakeTarget{name: TargetS3, batch: 5, deliver: func(context.Context, []audit.ChainedEvent) error {
		cancel()
		return &DeliveryError{Code: "unreachable", Err: context.Canceled}
	}}
	_, _, err := newTestService(o, nil, tgt).DeliverDue(ctx, tgt)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(o.released) != 2 || len(o.retried) != 0 {
		t.Fatalf("released=%v retried=%v", o.released, o.retried)
	}
	if got := o.released[1]; !got.Equal(o.rows[1].NextAttemptAt) {
		t.Errorf("released at %v, want the row's own next attempt", got)
	}
}

func TestDeliverDueBoundsADelivery(t *testing.T) {
	kind := store.KindAuditPrefix + TargetS3
	o := newFakeOutbox(eventRow(t, 1, kind, 0))
	tgt := &fakeTarget{name: TargetS3, batch: 5, deliver: func(ctx context.Context, _ []audit.ChainedEvent) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	svc := newTestService(o, nil, tgt)
	svc.deliverTimeout = 50 * time.Millisecond
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	var err error
	go func() {
		_, _, err = svc.DeliverDue(parent, tgt)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("DeliverDue did not return within 1s: the delivery was not bounded")
	}
	if err != nil {
		t.Fatalf("err = %v, want nil: a timed-out delivery is a retry, not a shutdown", err)
	}
	if parent.Err() != nil {
		t.Fatalf("parent context ended: %v", parent.Err())
	}
	if _, ok := o.retried[1]; !ok {
		t.Fatalf("row 1 not rescheduled; retried=%v released=%v", o.retried, o.released)
	}
	if len(o.released) != 0 {
		t.Fatalf("rows released on a live service: %v", o.released)
	}
	if o.codes[1] != "unreachable" {
		t.Errorf("code = %q, want the ErrorCode of the timeout", o.codes[1])
	}
}

func TestSealAllLoopsUntilAShortBatch(t *testing.T) {
	results := []int{500, 500, 3}
	calls := 0
	seal := func(context.Context, time.Time) (int, error) {
		n := results[calls]
		calls++
		return n, nil
	}
	total, err := newTestService(newFakeOutbox(), seal).SealAll(context.Background())
	if err != nil || total != 1003 || calls != 3 {
		t.Fatalf("total=%d calls=%d err=%v", total, calls, err)
	}
}

func TestSealAllStopsOnError(t *testing.T) {
	calls := 0
	seal := func(context.Context, time.Time) (int, error) {
		calls++
		if calls == 2 {
			return 0, errors.New("db down")
		}
		return audit.SealBatch, nil
	}
	total, err := newTestService(newFakeOutbox(), seal).SealAll(context.Background())
	if err == nil || total != audit.SealBatch || calls != 2 {
		t.Fatalf("total=%d calls=%d err=%v", total, calls, err)
	}
}

func TestRunKeepsDeliveringToOneTargetWhileAnotherHangs(t *testing.T) {
	o := newFakeOutbox(eventRow(t, 1, store.KindAuditPrefix+TargetS3, 0), eventRow(t, 2, store.KindAuditPrefix+TargetWebhook, 0))
	hung := &fakeTarget{name: TargetS3, batch: 5, deliver: func(ctx context.Context, _ []audit.ChainedEvent) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	ok := &fakeTarget{name: TargetWebhook, batch: 5}
	svc := newTestService(o, func(context.Context, time.Time) (int, error) { return 0, nil }, hung, ok)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { svc.Run(ctx, 10*time.Millisecond); close(done) }()

	deadline := time.Now().Add(2 * time.Second)
	for {
		o.mu.Lock()
		delivered := o.rows[2].State == "sent"
		o.mu.Unlock()
		if delivered {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the webhook row was not delivered while the S3 target hung")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

func TestRunStopsWhenContextEnds(t *testing.T) {
	tgt := &fakeTarget{name: TargetS3, batch: 5}
	svc := newTestService(newFakeOutbox(), func(context.Context, time.Time) (int, error) { return 0, nil }, tgt)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { svc.Run(ctx, 5*time.Millisecond); close(done) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return within 1s of cancel")
	}
}
