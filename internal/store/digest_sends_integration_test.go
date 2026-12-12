//go:build integration

package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// digestTimes returns the scheduled moment of a digest, its period (the week
// before it) and the moment the claim is made.
func digestTimes() (dueAt, from, to, now time.Time) {
	dueAt = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	return dueAt, dueAt.AddDate(0, 0, -7), dueAt, dueAt.Add(time.Minute)
}

func TestClaimDigestSendOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	dueAt, from, to, now := digestTimes()

	send, ok, err := ClaimDigestSend(ctx, pool, "#claim-once", dueAt, from, to, now, 10*time.Minute)
	if err != nil || !ok {
		t.Fatalf("first claim = ok %v, err %v; want ok", ok, err)
	}
	if send.State != DigestBuilding || !send.PeriodFrom.Equal(from) || !send.PeriodTo.Equal(to) {
		t.Errorf("first claim = %+v; want building for the period %v to %v", send, from, to)
	}
	if _, ok, err := ClaimDigestSend(ctx, pool, "#claim-once", dueAt, from, to, now, 10*time.Minute); err != nil || ok {
		t.Errorf("second claim = ok %v, err %v; want not ok", ok, err)
	}
}

func TestClaimDigestSendTakesOverAnExpiredClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	dueAt, from, to, now := digestTimes()

	first, ok, err := ClaimDigestSend(ctx, pool, "#claim-expired", dueAt, from, to, now, 10*time.Minute)
	if err != nil || !ok {
		t.Fatalf("first claim = ok %v, err %v; want ok", ok, err)
	}
	again, ok, err := ClaimDigestSend(ctx, pool, "#claim-expired", dueAt, from, to, now.Add(11*time.Minute), 10*time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim after the lease ran out = ok %v, err %v; want ok", ok, err)
	}
	if again.ID != first.ID {
		t.Errorf("takeover id = %d, want the same row %d", again.ID, first.ID)
	}
}

func TestClaimDigestSendRefusesAFinishedSend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	dueAt, from, to, now := digestTimes()

	send, ok, err := ClaimDigestSend(ctx, pool, "#claim-finished", dueAt, from, to, now, 10*time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim = ok %v, err %v; want ok", ok, err)
	}
	if err := FinishDigestSend(ctx, pool, send.ID, DigestQueued, SummaryByTemplate, "", "", now); err != nil {
		t.Fatalf("FinishDigestSend: %v", err)
	}
	if _, ok, err := ClaimDigestSend(ctx, pool, "#claim-finished", dueAt, from, to, now.Add(time.Hour), 10*time.Minute); err != nil || ok {
		t.Errorf("claim of a queued send = ok %v, err %v; want not ok", ok, err)
	}
}

func TestClaimDigestSendConcurrentClaimsOneWins(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	dueAt, from, to, now := digestTimes()

	const callers = 10
	var wg sync.WaitGroup
	results := make([]bool, callers)
	errs := make([]error, callers)
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, results[i], errs[i] = ClaimDigestSend(ctx, pool, "#claim-race", dueAt, from, to, now, 10*time.Minute)
		}()
	}
	wg.Wait()

	wins := 0
	for i := range callers {
		if errs[i] != nil {
			t.Errorf("caller %d: err %v", i, errs[i])
		}
		if results[i] {
			wins++
		}
	}
	if wins != 1 {
		t.Errorf("%d callers won the claim, want exactly one", wins)
	}
}

func TestFinishDigestSendRecordsTheResult(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	dueAt, from, to, now := digestTimes()

	send, ok, err := ClaimDigestSend(ctx, pool, "#finish-record", dueAt, from, to, now, 10*time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim = ok %v, err %v; want ok", ok, err)
	}
	finished := now.Add(2 * time.Minute)
	if err := FinishDigestSend(ctx, pool, send.ID, DigestQueued, SummaryByAssistant, testRequestID, "", finished); err != nil {
		t.Fatalf("FinishDigestSend: %v", err)
	}

	var state, summaryBy, fallbackReason string
	var requestID *string
	var finishedAt, claimedUntil *time.Time
	err = pool.QueryRow(ctx, `SELECT state, summary_by, assistant_request_id::text, fallback_reason, finished_at, claimed_until
		FROM team_digest_sends WHERE id = $1`, send.ID).
		Scan(&state, &summaryBy, &requestID, &fallbackReason, &finishedAt, &claimedUntil)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if state != DigestQueued || summaryBy != SummaryByAssistant || fallbackReason != "" {
		t.Errorf("row = state %q, summary_by %q, fallback %q; want queued, assistant, no fallback", state, summaryBy, fallbackReason)
	}
	if requestID == nil || *requestID != testRequestID {
		t.Errorf("assistant_request_id = %v, want %s", requestID, testRequestID)
	}
	if finishedAt == nil || !finishedAt.Equal(finished) {
		t.Errorf("finished_at = %v, want %v", finishedAt, finished)
	}
	if claimedUntil != nil {
		t.Errorf("claimed_until = %v, want NULL", claimedUntil)
	}

	if err := FinishDigestSend(ctx, pool, send.ID, DigestQueued, SummaryByAssistant, testRequestID, "", finished); !errors.Is(err, ErrNotFound) {
		t.Errorf("second finish = %v, want ErrNotFound", err)
	}

	building, ok, err := ClaimDigestSend(ctx, pool, "#finish-building", dueAt, from, to, now, 10*time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim = ok %v, err %v; want ok", ok, err)
	}
	if err := FinishDigestSend(ctx, pool, building.ID, DigestBuilding, "", "", "", finished); err == nil {
		t.Errorf("finish with state %q succeeded, want an error", DigestBuilding)
	}
}

func TestDigestSendsAreSeparatePerChannel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	dueAt, from, to, now := digestTimes()

	for _, channel := range []string{"#a", "#b"} {
		if _, ok, err := ClaimDigestSend(ctx, pool, channel, dueAt, from, to, now, 10*time.Minute); err != nil || !ok {
			t.Errorf("claim of %s = ok %v, err %v; want ok", channel, ok, err)
		}
	}
}

func TestReleaseDigestSendMakesABuildingSendClaimable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	dueAt, from, to, now := digestTimes()

	send, ok, err := ClaimDigestSend(ctx, pool, "#release", dueAt, from, to, now, 10*time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim = ok %v, err %v", ok, err)
	}
	if err := ReleaseDigestSend(ctx, pool, send.ID, now.Add(time.Minute)); err != nil {
		t.Fatalf("ReleaseDigestSend: %v", err)
	}
	again, ok, err := ClaimDigestSend(ctx, pool, "#release", dueAt, from, to, now.Add(2*time.Minute), 10*time.Minute)
	if err != nil || !ok || again.ID != send.ID {
		t.Errorf("claim after release = %+v, ok %v, err %v; want the same send", again, ok, err)
	}
}

func TestReleaseDigestSendLeavesAFinishedSendAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	dueAt, from, to, now := digestTimes()

	send, _, err := ClaimDigestSend(ctx, pool, "#release-done", dueAt, from, to, now, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := FinishDigestSend(ctx, pool, send.ID, DigestQueued, SummaryByTemplate, "", "", now); err != nil {
		t.Fatal(err)
	}
	if err := ReleaseDigestSend(ctx, pool, send.ID, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("ReleaseDigestSend of a queued send = %v, want ErrNotFound", err)
	}
}
