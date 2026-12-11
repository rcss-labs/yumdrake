//go:build integration

package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	cardTestRequestID = "11111111-1111-4111-8111-111111111111"
	cardTestCardID    = "22222222-2222-4222-8222-222222222222"
	cardTestJobCardID = "33333333-3333-4333-8333-333333333333"
)

// insertCardTestRequest stores the ledger row a card refers to.
func insertCardTestRequest(t *testing.T, pool *pgxpool.Pool, id string, userID int64, startedAt time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO assistant_requests (id, user_id, started_at, task, provider, model) VALUES ($1, $2, $3, 'ask', 'fake', 'fake')`,
		id, userID, startedAt); err != nil {
		t.Fatalf("insert assistant_requests: %v", err)
	}
}

func cardTestRunCard(id string, userID int64, kind string, runID, jobID *int64, createdAt time.Time) AssistantCard {
	return AssistantCard{
		ID: id, RequestID: cardTestRequestID, UserID: userID, Kind: kind,
		RunID: runID, JobID: jobID, Params: json.RawMessage(`{}`), CreatedAt: createdAt,
	}
}

func int64Ptr(v int64) *int64 { return &v }

func TestClaimAssistantCard(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	insertCardTestRequest(t, pool, cardTestRequestID, 1, now)
	if err := InsertAssistantCard(ctx, pool, cardTestRunCard(cardTestCardID, 1, CardRerunFailed, int64Ptr(7), nil, now)); err != nil {
		t.Fatalf("InsertAssistantCard: %v", err)
	}

	cases := []struct {
		name   string
		id     string
		userID int64
		kind   string
		runID  *int64
		at     time.Time
		wantOK bool
	}{
		{name: "other user", id: cardTestCardID, userID: 2, kind: CardRerunFailed, runID: int64Ptr(7), at: now},
		{name: "other kind", id: cardTestCardID, userID: 1, kind: CardCancel, runID: int64Ptr(7), at: now},
		{name: "other run", id: cardTestCardID, userID: 1, kind: CardRerunFailed, runID: int64Ptr(8), at: now},
		{name: "no run named", id: cardTestCardID, userID: 1, kind: CardRerunFailed, at: now},
		{name: "25 hours later", id: cardTestCardID, userID: 1, kind: CardRerunFailed, runID: int64Ptr(7), at: now.Add(25 * time.Hour)},
		{name: "malformed id", id: "not-a-uuid", userID: 1, kind: CardRerunFailed, runID: int64Ptr(7), at: now},
		{name: "unknown uuid", id: "44444444-4444-4444-8444-444444444444", userID: 1, kind: CardRerunFailed, runID: int64Ptr(7), at: now},
		{name: "matching call", id: cardTestCardID, userID: 1, kind: CardRerunFailed, runID: int64Ptr(7), at: now, wantOK: true},
		{name: "second claim of the same card", id: cardTestCardID, userID: 1, kind: CardRerunFailed, runID: int64Ptr(7), at: now},
	}
	for _, tc := range cases {
		got, err := ClaimAssistantCard(ctx, pool, tc.id, tc.userID, tc.kind, tc.runID, nil, "", tc.at)
		if err != nil {
			t.Fatalf("%s: ClaimAssistantCard: %v", tc.name, err)
		}
		if got != tc.wantOK {
			t.Errorf("%s: claimed = %v, want %v", tc.name, got, tc.wantOK)
		}
	}

	if err := ReleaseAssistantCard(ctx, pool, cardTestCardID, now); err != nil {
		t.Fatalf("ReleaseAssistantCard: %v", err)
	}
	got, err := ClaimAssistantCard(ctx, pool, cardTestCardID, 1, CardRerunFailed, int64Ptr(7), nil, "", now)
	if err != nil || !got {
		t.Fatalf("claim after release = %v, %v; want true, nil", got, err)
	}
	// A release for another claim's time leaves the card claimed.
	if err := ReleaseAssistantCard(ctx, pool, cardTestCardID, now.Add(-time.Second)); err != nil {
		t.Fatalf("ReleaseAssistantCard: %v", err)
	}
	if got, _ := ClaimAssistantCard(ctx, pool, cardTestCardID, 1, CardRerunFailed, int64Ptr(7), nil, "", now); got {
		t.Error("a release made at another time freed the card")
	}
}

func TestClaimAssistantCardByJobAndEnvironment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	insertCardTestRequest(t, pool, cardTestRequestID, 1, now)
	card := cardTestRunCard(cardTestJobCardID, 1, CardRun, nil, int64Ptr(3), now)
	card.Params = json.RawMessage(`{"environment":"staging"}`)
	if err := InsertAssistantCard(ctx, pool, card); err != nil {
		t.Fatalf("InsertAssistantCard: %v", err)
	}

	for _, tc := range []struct {
		name        string
		jobID       int64
		environment string
		want        bool
	}{
		{"other job", 4, "staging", false},
		{"other environment", 3, "prod-eu", false},
		{"no environment", 3, "", false},
		{"job and environment", 3, "staging", true},
	} {
		got, err := ClaimAssistantCard(ctx, pool, cardTestJobCardID, 1, CardRun, nil, int64Ptr(tc.jobID), tc.environment, now)
		if err != nil || got != tc.want {
			t.Errorf("%s: claimed = %v, err = %v; want %v, nil", tc.name, got, err, tc.want)
		}
	}
}

func TestPurgeAssistantCards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	insertCardTestRequest(t, pool, cardTestRequestID, 1, now)
	const oldID = "55555555-5555-4555-8555-555555555555"
	const recentID = "66666666-6666-4666-8666-666666666666"
	if err := InsertAssistantCard(ctx, pool, cardTestRunCard(oldID, 1, CardCancel, int64Ptr(7), nil, now.Add(-25*time.Hour))); err != nil {
		t.Fatalf("insert old card: %v", err)
	}
	if err := InsertAssistantCard(ctx, pool, cardTestRunCard(recentID, 1, CardCancel, int64Ptr(7), nil, now.Add(-23*time.Hour))); err != nil {
		t.Fatalf("insert recent card: %v", err)
	}

	purged, err := PurgeAssistantCards(ctx, pool, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("PurgeAssistantCards: %v", err)
	}
	if purged != 1 {
		t.Fatalf("purged %d cards, want 1", purged)
	}
	var remaining []string
	rows, err := pool.Query(ctx, `SELECT id::text FROM assistant_cards ORDER BY id`)
	if err != nil {
		t.Fatalf("list cards: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan card: %v", err)
		}
		remaining = append(remaining, id)
	}
	if len(remaining) != 1 || remaining[0] != recentID {
		t.Fatalf("remaining cards = %v, want [%s]", remaining, recentID)
	}
}

func TestCardsDieWithTheirRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	insertCardTestRequest(t, pool, cardTestRequestID, 1, now)
	if err := InsertAssistantCard(ctx, pool, cardTestRunCard(cardTestCardID, 1, CardRerunFailed, int64Ptr(7), nil, now)); err != nil {
		t.Fatalf("InsertAssistantCard: %v", err)
	}

	if _, err := pool.Exec(ctx, `DELETE FROM assistant_requests WHERE id = $1`, cardTestRequestID); err != nil {
		t.Fatalf("delete request: %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM assistant_cards WHERE request_id = $1`, cardTestRequestID).Scan(&count); err != nil {
		t.Fatalf("count cards: %v", err)
	}
	if count != 0 {
		t.Fatalf("%d cards survived their request", count)
	}
}
