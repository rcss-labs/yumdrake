//go:build integration

package convo

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"
)

func TestSweepDeletesOldConversations(t *testing.T) {
	store, pool := newStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	retention := 720 * time.Hour
	if err := store.Create(ctx, testConversation(convoOne, 1, "ask", `{}`, now.Add(-31*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(ctx, testConversation(convoTwo, 1, "ask", `{}`, now.Add(-29*24*time.Hour))); err != nil {
		t.Fatal(err)
	}

	deleted, ran, err := sweepOnce(ctx, pool, store, now.Add(-retention))
	if err != nil {
		t.Fatal(err)
	}
	if !ran || deleted != 1 {
		t.Errorf("ran=%v deleted=%d, want ran=true deleted=1", ran, deleted)
	}
	if _, _, _, err := store.Get(ctx, 1, convoTwo); err != nil {
		t.Errorf("29-day-old conversation: %v", err)
	}
	if _, _, _, err := store.Get(ctx, 1, convoOne); !errors.Is(err, ErrNotFound) {
		t.Errorf("31-day-old conversation: got %v, want ErrNotFound", err)
	}
}

func TestSweepSkipsWhenAnotherHoldsTheLock(t *testing.T) {
	store, pool := newStore(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	cutoff := now.Add(-720 * time.Hour)
	if err := store.Create(ctx, testConversation(convoOne, 1, "ask", `{}`, now.Add(-31*24*time.Hour))); err != nil {
		t.Fatal(err)
	}

	holder, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Release()
	if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock(727001)`); err != nil {
		t.Fatal(err)
	}

	deleted, ran, err := sweepOnce(ctx, pool, store, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if ran || deleted != 0 {
		t.Errorf("while locked: ran=%v deleted=%d, want ran=false deleted=0", ran, deleted)
	}
	if _, _, _, err := store.Get(ctx, 1, convoOne); err != nil {
		t.Errorf("conversation deleted while the lock was held: %v", err)
	}

	if _, err := holder.Exec(ctx, `SELECT pg_advisory_unlock(727001)`); err != nil {
		t.Fatal(err)
	}
	deleted, ran, err = sweepOnce(ctx, pool, store, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if !ran || deleted != 1 {
		t.Errorf("after unlock: ran=%v deleted=%d, want ran=true deleted=1", ran, deleted)
	}
}

func TestRunRetentionStopsWithItsContext(t *testing.T) {
	store, pool := newStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	logger := slog.New(slog.DiscardHandler)
	done := make(chan struct{})
	go func() {
		RunRetention(ctx, pool, store, 720*time.Hour, time.Hour, time.Now, logger)
		close(done)
	}()

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunRetention did not return after its context ended")
	}
}
