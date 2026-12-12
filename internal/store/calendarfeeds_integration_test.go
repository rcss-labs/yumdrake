//go:build integration

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func feedHash(b byte) []byte {
	hash := make([]byte, 32)
	for i := range hash {
		hash[i] = b
	}
	return hash
}

func TestCalendarFeedPutReadReplaceDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	user, err := CreateLocalUser(ctx, pool, "feed-owner@example.com", "Feed Owner", "local", "hash")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)

	if _, err := CalendarFeedOf(ctx, pool, user.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("feed before any = %v, want ErrNotFound", err)
	}
	put, err := PutCalendarFeed(ctx, pool, user.ID, feedHash(1), now)
	if err != nil || put.UserID != user.ID || !put.CreatedAt.Equal(now) || put.LastUsedAt != nil {
		t.Fatalf("put = %+v, %v", put, err)
	}
	byHash, err := CalendarFeedByHash(ctx, pool, feedHash(1))
	if err != nil || byHash.UserID != user.ID {
		t.Fatalf("by hash = %+v, %v", byHash, err)
	}
	of, err := CalendarFeedOf(ctx, pool, user.ID)
	if err != nil || !of.CreatedAt.Equal(now) {
		t.Fatalf("of = %+v, %v", of, err)
	}

	// A touch is recorded, then a new link clears it and retires the old hash.
	if err := TouchCalendarFeed(ctx, pool, user.ID, now.Add(time.Minute), time.Minute); err != nil {
		t.Fatal(err)
	}
	if of, _ := CalendarFeedOf(ctx, pool, user.ID); of.LastUsedAt == nil {
		t.Fatal("touch did not record a use")
	}
	later := now.Add(time.Hour)
	replaced, err := PutCalendarFeed(ctx, pool, user.ID, feedHash(2), later)
	if err != nil || !replaced.CreatedAt.Equal(later) || replaced.LastUsedAt != nil {
		t.Fatalf("replace = %+v, %v", replaced, err)
	}
	if _, err := CalendarFeedByHash(ctx, pool, feedHash(1)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old hash = %v, want ErrNotFound", err)
	}
	if _, err := CalendarFeedByHash(ctx, pool, feedHash(2)); err != nil {
		t.Fatalf("new hash: %v", err)
	}

	if err := DeleteCalendarFeed(ctx, pool, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := CalendarFeedByHash(ctx, pool, feedHash(2)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("hash after delete = %v, want ErrNotFound", err)
	}
	if err := DeleteCalendarFeed(ctx, pool, user.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
}

func TestTouchCalendarFeedWritesAtMostOncePerInterval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	user, err := CreateLocalUser(ctx, pool, "feed-touch@example.com", "Feed Touch", "local", "hash")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := PutCalendarFeed(ctx, pool, user.ID, feedHash(3), start); err != nil {
		t.Fatal(err)
	}
	lastUsed := func() time.Time {
		feed, err := CalendarFeedOf(ctx, pool, user.ID)
		if err != nil || feed.LastUsedAt == nil {
			t.Fatalf("feed = %+v, %v", feed, err)
		}
		return *feed.LastUsedAt
	}
	first := start.Add(time.Second)
	if err := TouchCalendarFeed(ctx, pool, user.ID, first, time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := lastUsed(); !got.Equal(first) {
		t.Fatalf("first touch = %v, want %v", got, first)
	}
	if err := TouchCalendarFeed(ctx, pool, user.ID, first.Add(30*time.Second), time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := lastUsed(); !got.Equal(first) {
		t.Fatalf("a touch within the interval wrote: %v", got)
	}
	third := first.Add(2 * time.Minute)
	if err := TouchCalendarFeed(ctx, pool, user.ID, third, time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := lastUsed(); !got.Equal(third) {
		t.Fatalf("a touch after the interval = %v, want %v", got, third)
	}
}

func TestDeletingAUserRemovesTheirCalendarFeed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	user, err := CreateLocalUser(ctx, pool, "feed-gone@example.com", "Feed Gone", "local", "hash")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PutCalendarFeed(ctx, pool, user.ID, feedHash(4), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := DeleteUser(ctx, pool, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := CalendarFeedByHash(ctx, pool, feedHash(4)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("feed after deleting the user = %v, want ErrNotFound", err)
	}
}
