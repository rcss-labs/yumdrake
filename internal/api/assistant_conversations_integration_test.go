//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const testConversationID = "5b2c1f0e-8d4a-4c3b-9a2e-1f0e8d4a4c3b"

// fakeConversationClient records the arguments of the conversation calls and
// answers with the errors and bodies a test sets. The other Client methods are
// never called by these routes.
type fakeConversationClient struct {
	assistantproxy.Client
	listBody   json.RawMessage
	listErr    error
	getBody    json.RawMessage
	getErr     error
	deleteErr  error
	listUser   int64
	getUser    int64
	getID      string
	deleteUser int64
	deleteID   string
	calls      int
}

func (f *fakeConversationClient) Conversations(_ context.Context, userID int64) (json.RawMessage, error) {
	f.calls++
	f.listUser = userID
	return f.listBody, f.listErr
}

func (f *fakeConversationClient) Conversation(_ context.Context, userID int64, id string) (json.RawMessage, error) {
	f.calls++
	f.getUser, f.getID = userID, id
	return f.getBody, f.getErr
}

func (f *fakeConversationClient) DeleteConversation(_ context.Context, userID int64, id string) error {
	f.calls++
	f.deleteUser, f.deleteID = userID, id
	return f.deleteErr
}

// enableAssistant stores settings with the assistant switched on and gives the
// harness the fake client.
func enableAssistant(t *testing.T, h *harness, client assistantproxy.Client) {
	t.Helper()
	settings := store.DefaultAssistantSettings()
	settings.Enabled = true
	if err := store.SaveAssistantSettings(context.Background(), h.pool, settings); err != nil {
		t.Fatalf("SaveAssistantSettings: %v", err)
	}
	h.rebuild(func(d *Deps) { d.Assistant = client })
}

func TestConversationsUseTheCallersID(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("ann")
	client := &fakeConversationClient{listBody: json.RawMessage(`[]`)}
	enableAssistant(t, h, client)
	sess := h.newSession(user.ID)

	rec := h.sessionSend(sess, http.MethodGet, "/api/v1/assistant/conversations?user=99", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body %s", rec.Code, rec.Body)
	}
	if client.listUser != user.ID {
		t.Errorf("client saw user %d, want the caller %d", client.listUser, user.ID)
	}
}

func TestConversationNotFound(t *testing.T) {
	h := newHarness(t)
	client := &fakeConversationClient{getErr: fmt.Errorf("%w: no such conversation", assistantproxy.ErrNotFound)}
	enableAssistant(t, h, client)
	user := h.newUser("ann")
	sess := h.newSession(user.ID)

	rec := h.sessionSend(sess, http.MethodGet, "/api/v1/assistant/conversations/"+testConversationID, nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("get status = %d, want 404; body %s", rec.Code, rec.Body)
	}
}

func TestConversationBadID(t *testing.T) {
	h := newHarness(t)
	client := &fakeConversationClient{}
	enableAssistant(t, h, client)
	user := h.newUser("ann")
	sess := h.newSession(user.ID)

	rec := h.sessionSend(sess, http.MethodGet, "/api/v1/assistant/conversations/not-a-uuid", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("get status = %d, want 404; body %s", rec.Code, rec.Body)
	}
	if client.calls != 0 {
		t.Errorf("client was called %d times for a malformed id, want 0", client.calls)
	}
}

func TestDeleteConversation(t *testing.T) {
	h := newHarness(t)
	client := &fakeConversationClient{}
	enableAssistant(t, h, client)
	user := h.newUser("ann")
	sess := h.newSession(user.ID)

	rec := h.sessionSend(sess, http.MethodDelete, "/api/v1/assistant/conversations/"+testConversationID, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d, want 204; body %s", rec.Code, rec.Body)
	}
	if client.deleteID != testConversationID || client.deleteUser != user.ID {
		t.Errorf("client saw (user %d, id %q), want (%d, %q)", client.deleteUser, client.deleteID, user.ID, testConversationID)
	}
}

func TestConversationsNeedASession(t *testing.T) {
	h := newHarness(t)
	client := &fakeConversationClient{listBody: json.RawMessage(`[]`)}
	enableAssistant(t, h, client)
	user := h.newUser("ann")
	token, _ := h.newToken(user.ID)

	code, _ := h.doRaw(http.MethodGet, "/api/v1/assistant/conversations", token, nil)
	if code != http.StatusForbidden {
		t.Errorf("list with a token = %d, want 403", code)
	}
	if client.calls != 0 {
		t.Errorf("client was called %d times for a token, want 0", client.calls)
	}
}

func TestConversationsOffWhenDisabled(t *testing.T) {
	h := newHarness(t)
	client := &fakeConversationClient{listBody: json.RawMessage(`[]`)}
	h.rebuild(func(d *Deps) { d.Assistant = client })
	user := h.newUser("ann")
	sess := h.newSession(user.ID)

	rec := h.sessionSend(sess, http.MethodGet, "/api/v1/assistant/conversations", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("list while disabled = %d, want 404", rec.Code)
	}
	if client.calls != 0 {
		t.Errorf("client was called %d times while disabled, want 0", client.calls)
	}
}

func TestConversationsUnavailable(t *testing.T) {
	h := newHarness(t)
	client := &fakeConversationClient{listErr: fmt.Errorf("%w: down", assistantproxy.ErrUnavailable)}
	enableAssistant(t, h, client)
	user := h.newUser("ann")
	sess := h.newSession(user.ID)

	rec := h.sessionSend(sess, http.MethodGet, "/api/v1/assistant/conversations", nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("list status = %d, want 503; body %s", rec.Code, rec.Body)
	}
	if code := errorCodeOf(rec); code != codeAssistantUnavailable {
		t.Errorf("error code = %q, want %q", code, codeAssistantUnavailable)
	}
}
