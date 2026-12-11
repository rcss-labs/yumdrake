//go:build integration

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/migrateddb"
)

func TestAssistantSweep(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Open(ctx, migrateddb.New(t))
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	now := time.Now()

	user, err := store.CreateLocalUser(ctx, pool, fmt.Sprintf("sweep-%d@example.test", now.UnixNano()), "sweep", "local", "not-a-real-hash")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	const (
		staleRequest = "11111111-1111-4111-8111-111111111111"
		freshRequest = "22222222-2222-4222-8222-222222222222"
		oldRequest   = "33333333-3333-4333-8333-333333333333"
		card         = "44444444-4444-4444-8444-444444444444"
		tokenHash    = "sweep-token-hash-that-is-not-real"
	)
	request := func(id string, startedAt time.Time) {
		t.Helper()
		if err := store.InsertAssistantRequest(ctx, pool, store.AssistantRequest{
			ID: id, UserID: user.ID, StartedAt: startedAt, Task: "ask", Provider: "fake", Model: "m",
			Outcome: "open",
		}); err != nil {
			t.Fatalf("InsertAssistantRequest: %v", err)
		}
	}
	request(staleRequest, now.Add(-11*time.Minute))
	request(freshRequest, now.Add(-1*time.Minute))
	request(oldRequest, now.Add(-401*24*time.Hour))
	if _, err := store.CreateAssistantToken(ctx, pool, user.ID, freshRequest, []byte(tokenHash), now.Add(-25*time.Hour)); err != nil {
		t.Fatalf("CreateAssistantToken: %v", err)
	}
	if err := store.InsertAssistantCard(ctx, pool, store.AssistantCard{
		ID: card, RequestID: freshRequest, UserID: user.ID, Kind: "rerun_failed",
		Params: json.RawMessage(`{}`), CreatedAt: now.Add(-25 * time.Hour),
	}); err != nil {
		t.Fatalf("InsertAssistantCard: %v", err)
	}

	if err := assistantSweep(ctx, pool, now); err != nil {
		t.Fatalf("assistantSweep: %v", err)
	}

	stale, err := store.AssistantRequestByID(ctx, pool, staleRequest)
	if err != nil {
		t.Fatalf("stale request: %v", err)
	}
	if stale.Outcome != "error" || stale.EndedAt == nil {
		t.Fatalf("stale request outcome %q ended %v, want error and ended", stale.Outcome, stale.EndedAt)
	}
	fresh, err := store.AssistantRequestByID(ctx, pool, freshRequest)
	if err != nil {
		t.Fatalf("fresh request: %v", err)
	}
	if fresh.Outcome != "open" || fresh.EndedAt != nil {
		t.Fatalf("fresh request outcome %q ended %v, want open", fresh.Outcome, fresh.EndedAt)
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	if n := count("SELECT count(*) FROM api_tokens WHERE hash = $1", []byte(tokenHash)); n != 0 {
		t.Fatalf("expired assistant token still stored (%d rows)", n)
	}
	if n := count("SELECT count(*) FROM assistant_cards WHERE id = $1", card); n != 0 {
		t.Fatalf("old assistant card still stored (%d rows)", n)
	}
	if n := count("SELECT count(*) FROM assistant_requests WHERE id = $1", oldRequest); n != 0 {
		t.Fatalf("request older than 400 days still stored (%d rows)", n)
	}
}
