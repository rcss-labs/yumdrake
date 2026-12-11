//go:build integration

package convo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
)

const (
	convoOne   = "11111111-1111-4111-8111-111111111111"
	convoTwo   = "22222222-2222-4222-8222-222222222222"
	convoThree = "33333333-3333-4333-8333-333333333333"
)

// newTestDatabase creates a fresh database with schema assistant, and drops it on cleanup.
func newTestDatabase(t *testing.T) (string, *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	base := os.Getenv("YUMDRAKE_TEST_DATABASE_URL")
	if base == "" {
		t.Fatal("YUMDRAKE_TEST_DATABASE_URL is not set")
	}
	admin, err := pgxpool.New(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)

	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := "assistant_test_" + hex.EncodeToString(suffix[:])
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})

	parsed, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Path = "/" + name
	dbURL := parsed.String()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS assistant"); err != nil {
		t.Fatal(err)
	}
	return dbURL, pool
}

func newStore(t *testing.T) (*PGStore, *pgxpool.Pool) {
	t.Helper()
	dbURL, pool := newTestDatabase(t)
	if err := Migrate(t.Context(), dbURL); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return NewStore(pool), pool
}

func testConversation(id string, userID int64, task, contextJSON string, updated time.Time) Conversation {
	return Conversation{
		ID:        id,
		UserID:    userID,
		Task:      task,
		Title:     "a title",
		Context:   json.RawMessage(contextJSON),
		Provider:  "fake",
		CreatedAt: updated,
		UpdatedAt: updated,
	}
}

func userMessages(at time.Time, texts ...string) []Message {
	var msgs []Message
	for _, text := range texts {
		content, _ := json.Marshal(map[string]string{"text": text})
		msgs = append(msgs, Message{Role: "user", Content: content, CreatedAt: at})
	}
	return msgs
}

func countRows(t *testing.T, pool *pgxpool.Pool, query, id string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), query, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOwnerOnly(t *testing.T) {
	store, _ := newStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Create(ctx, testConversation(convoOne, 1, "ask", `{}`, now)); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, 1, convoOne, userMessages(now, "hello"), nil, nil, now); err != nil {
		t.Fatal(err)
	}

	if _, _, _, err := store.Get(ctx, 2, convoOne); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get by user 2: got %v, want ErrNotFound", err)
	}
	if err := store.Append(ctx, 2, convoOne, userMessages(now, "intruder"), nil, nil, now); !errors.Is(err, ErrNotFound) {
		t.Errorf("Append by user 2: got %v, want ErrNotFound", err)
	}
	if err := store.Delete(ctx, 2, convoOne); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete by user 2: got %v, want ErrNotFound", err)
	}
	list, err := store.List(ctx, 2, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Errorf("List(2) returned %d conversations, want 0", len(list))
	}
	conv, msgs, _, err := store.Get(ctx, 1, convoOne)
	if err != nil {
		t.Fatal(err)
	}
	if conv.ID != convoOne || len(msgs) != 1 {
		t.Errorf("row changed by another user: id %s, %d messages", conv.ID, len(msgs))
	}
}

func TestAppendContinuesSeq(t *testing.T) {
	store, _ := newStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Create(ctx, testConversation(convoOne, 1, "ask", `{}`, now)); err != nil {
		t.Fatal(err)
	}
	entries := []redact.Entry{{Placeholder: "[[secret_1]]", Kind: "token", Value: "abc"}}
	if err := store.Append(ctx, 1, convoOne, userMessages(now, "one", "two"), entries, nil, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, 1, convoOne, userMessages(now, "three", "four", "five"), entries, nil, now); err != nil {
		t.Fatal(err)
	}
	_, msgs, stored, err := store.Get(ctx, 1, convoOne)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 5 {
		t.Fatalf("got %d messages, want 5", len(msgs))
	}
	for i, m := range msgs {
		if m.Seq != i+1 {
			t.Errorf("message %d has seq %d, want %d", i, m.Seq, i+1)
		}
	}
	if len(stored) != 1 {
		t.Errorf("got %d redaction entries, want 1 (appended twice)", len(stored))
	}
}

func TestDeleteCascades(t *testing.T) {
	store, pool := newStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Create(ctx, testConversation(convoOne, 1, "ask", `{}`, now)); err != nil {
		t.Fatal(err)
	}
	entries := []redact.Entry{{Placeholder: "[[secret_1]]", Kind: "token", Value: "abc"}}
	if err := store.Append(ctx, 1, convoOne, userMessages(now, "hello"), entries, nil, now); err != nil {
		t.Fatal(err)
	}
	const messagesQuery = `SELECT count(*) FROM assistant.messages WHERE conversation_id = $1::uuid`
	const mapQuery = `SELECT count(*) FROM assistant.redaction_map WHERE conversation_id = $1::uuid`
	if n := countRows(t, pool, messagesQuery, convoOne); n != 1 {
		t.Fatalf("before delete: %d messages, want 1", n)
	}
	if n := countRows(t, pool, mapQuery, convoOne); n != 1 {
		t.Fatalf("before delete: %d map rows, want 1", n)
	}
	if err := store.Delete(ctx, 1, convoOne); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, pool, messagesQuery, convoOne); n != 0 {
		t.Errorf("after delete: %d messages left, want 0", n)
	}
	if n := countRows(t, pool, mapQuery, convoOne); n != 0 {
		t.Errorf("after delete: %d map rows left, want 0", n)
	}
}

func TestFindPlanSummary(t *testing.T) {
	store, _ := newStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	older := testConversation(convoOne, 1, "plan_summary", `{"run_id":7,"manifest_id":"m1"}`, now.Add(-time.Hour))
	newer := testConversation(convoTwo, 1, "plan_summary", `{"run_id":7,"manifest_id":"m1"}`, now)
	for _, c := range []Conversation{older, newer} {
		if err := store.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}

	id, found, err := store.FindPlanSummary(ctx, 1, 7, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if !found || id != convoTwo {
		t.Errorf("run 7 manifest m1: got (%q, %v), want the newer conversation %q", id, found, convoTwo)
	}
	if _, found, _ := store.FindPlanSummary(ctx, 1, 7, "m2"); found {
		t.Error("run 7 manifest m2: found a conversation, want none")
	}
	if _, found, _ := store.FindPlanSummary(ctx, 2, 7, "m1"); found {
		t.Error("another user found the conversation, want none")
	}
}

func TestDeleteOlderThan(t *testing.T) {
	store, _ := newStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Create(ctx, testConversation(convoOne, 1, "ask", `{}`, now.Add(-31*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(ctx, testConversation(convoTwo, 1, "ask", `{}`, now.Add(-29*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	deleted, err := store.DeleteOlderThan(ctx, now.Add(-30*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Errorf("deleted %d conversations, want 1", deleted)
	}
	if _, _, _, err := store.Get(ctx, 1, convoTwo); err != nil {
		t.Errorf("29-day-old conversation: %v", err)
	}
	if _, _, _, err := store.Get(ctx, 1, convoOne); !errors.Is(err, ErrNotFound) {
		t.Errorf("31-day-old conversation: got %v, want ErrNotFound", err)
	}
}

func TestDeleteUser(t *testing.T) {
	store, _ := newStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, c := range []Conversation{
		testConversation(convoOne, 2, "ask", `{}`, now),
		testConversation(convoTwo, 2, "ask", `{}`, now),
		testConversation(convoThree, 1, "ask", `{}`, now),
	} {
		if err := store.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := store.DeleteUser(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Errorf("DeleteUser(2) returned %d, want 2", deleted)
	}
	if _, _, _, err := store.Get(ctx, 1, convoThree); err != nil {
		t.Errorf("user 1 conversation after DeleteUser(2): %v", err)
	}
}

func TestMigrateIsRepeatable(t *testing.T) {
	dbURL, pool := newTestDatabase(t)
	ctx := t.Context()
	if err := Migrate(ctx, dbURL); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	if err := Migrate(ctx, dbURL); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var inAssistant, elsewhere int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'assistant' AND table_name IN ('conversations', 'messages', 'redaction_map')`).Scan(&inAssistant); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables
		WHERE table_schema NOT IN ('assistant', 'pg_catalog', 'information_schema')`).Scan(&elsewhere); err != nil {
		t.Fatal(err)
	}
	if inAssistant != 3 {
		t.Errorf("tables in schema assistant: %d, want 3", inAssistant)
	}
	if elsewhere != 0 {
		t.Errorf("tables outside schema assistant: %d, want 0", elsewhere)
	}
}

func TestGarbageID(t *testing.T) {
	store, _ := newStore(t)
	ctx := t.Context()
	if _, _, _, err := store.Get(ctx, 1, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get: got %v, want ErrNotFound", err)
	}
	if err := store.Append(ctx, 1, "not-a-uuid", userMessages(time.Now(), "x"), nil, nil, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("Append: got %v, want ErrNotFound", err)
	}
	if err := store.Delete(ctx, 1, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Delete: got %v, want ErrNotFound", err)
	}
}

func TestAppendKeepsTheUnionOfLabels(t *testing.T) {
	store, _ := newStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Create(ctx, testConversation(convoOne, 1, "ask", `{}`, now)); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, 1, convoOne, userMessages(now, "one"), nil, []string{"sandbox", "production"}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, 1, convoOne, userMessages(now, "two"), nil, []string{"production", "staging"}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Append(ctx, 1, convoOne, userMessages(now, "three"), nil, nil, now); err != nil {
		t.Fatal(err)
	}
	conv, _, _, err := store.Get(ctx, 1, convoOne)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(conv.Labels, ","), "production,sandbox,staging"; got != want {
		t.Errorf("labels = %q, want %q", got, want)
	}
}
