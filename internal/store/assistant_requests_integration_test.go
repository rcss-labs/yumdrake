//go:build integration

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

const (
	ledgerReqA = "00000000-0000-0000-0000-00000000000a"
	ledgerReqB = "00000000-0000-0000-0000-00000000000b"
	ledgerReqC = "00000000-0000-0000-0000-00000000000c"
	ledgerReqD = "00000000-0000-0000-0000-00000000000d"
)

func ledgerRequest(id string, userID int64, startedAt time.Time, unitsIn, unitsOut, costMicros int64) AssistantRequest {
	return AssistantRequest{
		ID:         id,
		UserID:     userID,
		StartedAt:  startedAt,
		Task:       "ask",
		Provider:   ProviderFake,
		Model:      "fast",
		UnitsIn:    unitsIn,
		UnitsOut:   unitsOut,
		CostMicros: costMicros,
		Outcome:    OutcomeOpen,
	}
}

func todayStart() time.Time {
	now := time.Now().UTC()
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

func TestAssistantLedger(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	dayStart := todayStart()
	started := dayStart.Add(time.Hour)

	rows := []AssistantRequest{
		ledgerRequest(ledgerReqA, 1, started, 1000, 200, 13000),
		ledgerRequest(ledgerReqB, 1, started, 3000, 500, 16500),
		ledgerRequest(ledgerReqC, 2, started, 10, 10, 100),
	}
	for _, r := range rows {
		if err := InsertAssistantRequest(ctx, pool, r); err != nil {
			t.Fatalf("InsertAssistantRequest(%s): %v", r.ID, err)
		}
	}

	units, err := AssistantUnitsSince(ctx, pool, 1, dayStart)
	if err != nil || units != 4700 {
		t.Fatalf("AssistantUnitsSince(1, dayStart) = %d, %v; want 4700", units, err)
	}
	units, err = AssistantUnitsSince(ctx, pool, 1, dayStart.Add(24*time.Hour))
	if err != nil || units != 0 {
		t.Fatalf("AssistantUnitsSince(1, tomorrow) = %d, %v; want 0", units, err)
	}
	cost, err := AssistantCostSince(ctx, pool, dayStart)
	if err != nil || cost != 29600 {
		t.Fatalf("AssistantCostSince(dayStart) = %d, %v; want 29600", cost, err)
	}
}

func TestAddUsageAccumulates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	if err := InsertAssistantRequest(ctx, pool, ledgerRequest(ledgerReqA, 1, time.Now().UTC(), 0, 0, 0)); err != nil {
		t.Fatalf("InsertAssistantRequest: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := AddAssistantUsage(ctx, pool, ledgerReqA, 100, 20, 500, true); err != nil {
			t.Fatalf("AddAssistantUsage: %v", err)
		}
	}
	got, err := AssistantRequestByID(ctx, pool, ledgerReqA)
	if err != nil {
		t.Fatalf("AssistantRequestByID: %v", err)
	}
	if got.UnitsIn != 200 || got.UnitsOut != 40 || got.CostMicros != 1000 {
		t.Fatalf("usage = (%d, %d, %d); want (200, 40, 1000)", got.UnitsIn, got.UnitsOut, got.CostMicros)
	}
}

func TestCloseIsIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	if err := InsertAssistantRequest(ctx, pool, ledgerRequest(ledgerReqA, 1, time.Now().UTC(), 0, 0, 0)); err != nil {
		t.Fatalf("InsertAssistantRequest: %v", err)
	}
	first := time.Now().UTC().Add(-time.Minute)
	if err := CloseAssistantRequest(ctx, pool, ledgerReqA, OutcomeDone, first); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := CloseAssistantRequest(ctx, pool, ledgerReqA, OutcomeError, time.Now().UTC()); err != nil {
		t.Fatalf("second close: %v", err)
	}
	got, err := AssistantRequestByID(ctx, pool, ledgerReqA)
	if err != nil {
		t.Fatalf("AssistantRequestByID: %v", err)
	}
	if got.Outcome != OutcomeDone {
		t.Fatalf("outcome = %q; want %q", got.Outcome, OutcomeDone)
	}
	if got.EndedAt == nil || !got.EndedAt.Equal(micro(first)) {
		t.Fatalf("ended_at = %v; want %v", got.EndedAt, micro(first))
	}
}

func TestCloseStaleAndPurge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC()
	old := ledgerRequest(ledgerReqA, 1, now.Add(-11*time.Minute), 0, 0, 0)
	recent := ledgerRequest(ledgerReqB, 1, now.Add(-9*time.Minute), 0, 0, 0)
	ancient := ledgerRequest(ledgerReqC, 1, now.Add(-401*24*time.Hour), 0, 0, 0)
	kept := ledgerRequest(ledgerReqD, 1, now.Add(-399*24*time.Hour), 0, 0, 0)
	for _, r := range []AssistantRequest{old, recent, ancient, kept} {
		if err := InsertAssistantRequest(ctx, pool, r); err != nil {
			t.Fatalf("InsertAssistantRequest(%s): %v", r.ID, err)
		}
	}

	closed, err := CloseStaleAssistantRequests(ctx, pool, now.Add(-10*time.Minute), now)
	if err != nil || closed != 3 {
		// 3: the 11-minute row, and the 401- and 399-day rows are both open and older than the cutoff.
		t.Fatalf("CloseStaleAssistantRequests = %d, %v", closed, err)
	}
	got, err := AssistantRequestByID(ctx, pool, ledgerReqA)
	if err != nil {
		t.Fatalf("AssistantRequestByID: %v", err)
	}
	if got.Outcome != OutcomeError || got.EndedAt == nil {
		t.Fatalf("stale row = outcome %q, ended_at %v; want error and closed", got.Outcome, got.EndedAt)
	}
	got, err = AssistantRequestByID(ctx, pool, ledgerReqB)
	if err != nil {
		t.Fatalf("AssistantRequestByID: %v", err)
	}
	if got.Outcome != OutcomeOpen || got.EndedAt != nil {
		t.Fatalf("recent row = outcome %q, ended_at %v; want still open", got.Outcome, got.EndedAt)
	}

	purged, err := PurgeAssistantRequests(ctx, pool, now.Add(-400*24*time.Hour))
	if err != nil || purged != 1 {
		t.Fatalf("PurgeAssistantRequests = %d, %v; want 1", purged, err)
	}
	if _, err := AssistantRequestByID(ctx, pool, ledgerReqC); !errors.Is(err, ErrNotFound) {
		t.Fatalf("purged row error = %v; want ErrNotFound", err)
	}
	if _, err := AssistantRequestByID(ctx, pool, ledgerReqD); err != nil {
		t.Fatalf("kept row: %v", err)
	}
}

func TestRequestByIDWithGarbage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	if _, err := AssistantRequestByID(ctx, pool, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AssistantRequestByID(\"x\") error = %v; want ErrNotFound", err)
	}
}
