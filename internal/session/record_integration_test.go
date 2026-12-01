//go:build integration

package session

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// otherID returns a well formed id different from id.
func otherID(id string) string {
	if other := id[:len(id)-1] + "A"; other != id {
		return other
	}
	return id[:len(id)-1] + "B"
}

// Valkey is not trusted to say who is signed in: a session record written by
// hand (no MAC) under the right key is no session, whatever user it names.
func TestAHandWrittenSessionRecordIsRefused(t *testing.T) {
	m, clock, _ := prefixedManager(t)
	ctx := context.Background()
	target := otherID(newSessionID(t, m))
	now := clock.Now().Format(time.RFC3339Nano)
	doc := fmt.Sprintf(`{"user_id":1,"created_at":%q,"last_seen_at":%q}`, now, now)
	if err := m.client.Do(ctx, m.client.B().Set().Key(m.sessionKey(target)).Value(doc).Px(time.Minute).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(ctx, target); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Get of a hand-written record = %v, want ErrNoSession", err)
	}
	if _, err := m.Peek(ctx, target); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Peek of a hand-written record = %v, want ErrNoSession", err)
	}
}

func newSessionID(t *testing.T, m *Manager) string {
	t.Helper()
	s, err := m.Create(context.Background(), randomUserID(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Delete(context.Background(), s.ID) })
	return s.ID
}

// A valid record copied under another key is refused: the MAC covers the key.
func TestASessionRecordCopiedToAnotherKeyIsRefused(t *testing.T) {
	m, _, _ := prefixedManager(t)
	ctx := context.Background()
	real := newSessionID(t, m)
	value, err := m.client.Do(ctx, m.client.B().Get().Key(m.sessionKey(real)).Build()).ToString()
	if err != nil {
		t.Fatal(err)
	}
	other := otherID(real)
	if err := m.client.Do(ctx, m.client.B().Set().Key(m.sessionKey(other)).Value(value).Px(time.Minute).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Get(ctx, other); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Get of a copied record = %v, want ErrNoSession", err)
	}
	if _, err := m.Get(ctx, real); err != nil {
		t.Fatalf("control: the real session no longer works: %v", err)
	}
}

// A record made with another key (another deployment's) is refused.
func TestASessionRecordWithAnotherKeyIsRefused(t *testing.T) {
	clock := newClock()
	prefix := fmt.Sprintf("test-%d-sess:", randomUserID(t))
	client := openClient(t, valkeyAddr(t))
	theirKey, err := DeriveRecordKey([]byte("another orchestrator-only secret"))
	if err != nil {
		t.Fatal(err)
	}
	theirs := NewManager(client, clock.Now, theirKey, WithKeyPrefix(prefix))
	ours := NewManager(client, clock.Now, TestRecordKey(), WithKeyPrefix(prefix))
	ctx := context.Background()
	id := newSessionID(t, theirs)
	if _, err := ours.Get(ctx, id); !errors.Is(err, ErrNoSession) {
		t.Fatalf("Get of a record sealed with another key = %v, want ErrNoSession", err)
	}
	if _, err := theirs.Get(ctx, id); err != nil {
		t.Fatalf("control: the sealing manager cannot read its own record: %v", err)
	}
}
