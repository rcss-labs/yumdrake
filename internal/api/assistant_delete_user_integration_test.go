//go:build integration

package api

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// deleteFake is the assistant service as user deletion needs it: it records the
// user ids whose conversations were deleted and answers with err.
type deleteFake struct {
	assistantproxy.Client
	mu      sync.Mutex
	deleted []int64
	err     error
}

func (f *deleteFake) DeleteUserConversations(_ context.Context, userID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, userID)
	return f.err
}

func (f *deleteFake) calls() []int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]int64(nil), f.deleted...)
}

func userGone(t *testing.T, h *harness, id int64) bool {
	t.Helper()
	_, err := store.UserByID(context.Background(), h.pool, id)
	if errors.Is(err, store.ErrNotFound) {
		return true
	}
	if err != nil {
		t.Fatalf("UserByID: %v", err)
	}
	return false
}

func TestDeleteUserAsksTheAssistant(t *testing.T) {
	h := newHarness(t)
	fake := &deleteFake{}
	h.rebuild(func(d *Deps) { d.Assistant = fake })
	user := h.newUser("leaving")

	h.expect(h.asAdmin("DELETE", "/api/v1/admin/users/"+idString(user.ID), nil), http.StatusNoContent, "")
	if got := fake.calls(); len(got) != 1 || got[0] != user.ID {
		t.Fatalf("assistant saw deletes %v, want [%d]", got, user.ID)
	}
}

func TestDeleteUserSurvivesAnAssistantFailure(t *testing.T) {
	h := newHarness(t)
	fake := &deleteFake{err: errors.New("assistant is down")}
	h.rebuild(func(d *Deps) { d.Assistant = fake })
	user := h.newUser("leaving")

	h.expect(h.asAdmin("DELETE", "/api/v1/admin/users/"+idString(user.ID), nil), http.StatusNoContent, "")
	if !userGone(t, h, user.ID) {
		t.Fatalf("user still exists after a delete that answered 204")
	}
}

func TestDeleteUserWithoutAnAssistant(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("leaving")

	h.expect(h.asAdmin("DELETE", "/api/v1/admin/users/"+idString(user.ID), nil), http.StatusNoContent, "")
	if !userGone(t, h, user.ID) {
		t.Fatalf("user still exists after a delete that answered 204")
	}
}
