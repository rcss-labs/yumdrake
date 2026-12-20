//go:build integration

package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	feedbackRequestID = "00000000-0000-4000-8000-0000000000f1"
	unknownRequestID  = "00000000-0000-4000-8000-0000000000ee"
	openedCardID      = "00000000-0000-4000-8000-0000000000c1"
)

func feedbackPath(id string) string { return "/api/v1/assistant/requests/" + id + "/feedback" }

func (h *harness) requestFeedback(id string) *int16 {
	h.t.Helper()
	var value *int16
	if err := h.pool.QueryRow(context.Background(), `SELECT feedback FROM assistant_requests WHERE id = $1`, id).Scan(&value); err != nil {
		h.t.Fatalf("read feedback: %v", err)
	}
	return value
}

func TestFeedbackIsSetAndClearedByTheOwnerOnly(t *testing.T) {
	h := newHarness(t)
	h.withAssistant()
	h.saveAssistant(func(*store.AssistantSettings) {})
	alice, bob := h.newUser("alice"), h.newUser("bob")
	aliceSession, bobSession := h.newSession(alice.ID), h.newSession(bob.ID)
	h.ledgerRow(feedbackRequestID, alice.ID, time.Now(), 10, 10, 0)

	put := func(session, id string, body any) int {
		return h.sessionSend(session, http.MethodPut, feedbackPath(id), body).Code
	}
	if code := put(aliceSession, feedbackRequestID, map[string]any{"feedback": 1}); code != http.StatusNoContent {
		t.Fatalf("owner rates helpful = %d, want 204", code)
	}
	if got := h.requestFeedback(feedbackRequestID); got == nil || *got != 1 {
		t.Fatalf("stored feedback = %v, want 1", got)
	}
	if code := put(aliceSession, feedbackRequestID, map[string]any{"feedback": -1}); code != http.StatusNoContent {
		t.Fatalf("owner changes the rating = %d, want 204", code)
	}
	if got := h.requestFeedback(feedbackRequestID); got == nil || *got != -1 {
		t.Fatalf("stored feedback = %v, want -1", got)
	}

	if code := put(bobSession, feedbackRequestID, map[string]any{"feedback": 1}); code != http.StatusNotFound {
		t.Errorf("another person's rating = %d, want 404", code)
	}
	if got := h.requestFeedback(feedbackRequestID); got == nil || *got != -1 {
		t.Errorf("another person changed the stored feedback to %v", got)
	}
	if code := put(aliceSession, unknownRequestID, map[string]any{"feedback": 1}); code != http.StatusNotFound {
		t.Errorf("unknown request = %d, want 404", code)
	}
	if code := put(aliceSession, "not-a-uuid", map[string]any{"feedback": 1}); code != http.StatusNotFound {
		t.Errorf("malformed id = %d, want 404", code)
	}
	if code := put(aliceSession, feedbackRequestID, map[string]any{"feedback": 2}); code != http.StatusBadRequest {
		t.Errorf("rating 2 = %d, want 400", code)
	}
	if code, _ := h.doRaw(http.MethodPut, feedbackPath(feedbackRequestID), h.adminToken, map[string]any{"feedback": 1}); code != http.StatusForbidden {
		t.Errorf("a token's rating = %d, want 403", code)
	}

	if code := put(aliceSession, feedbackRequestID, map[string]any{"feedback": nil}); code != http.StatusNoContent {
		t.Fatalf("owner clears the rating = %d, want 204", code)
	}
	if got := h.requestFeedback(feedbackRequestID); got != nil {
		t.Fatalf("stored feedback = %d after clearing, want null", *got)
	}
}

func (h *harness) cardOpenedAt(id string) *time.Time {
	h.t.Helper()
	var opened *time.Time
	if err := h.pool.QueryRow(context.Background(), `SELECT opened_at FROM assistant_cards WHERE id = $1`, id).Scan(&opened); err != nil {
		h.t.Fatalf("read card: %v", err)
	}
	return opened
}

func TestCardOpenedIsMarkedOnceAndOnlyByTheOwner(t *testing.T) {
	h := newHarness(t)
	h.withAssistant()
	h.saveAssistant(func(*store.AssistantSettings) {})
	alice, bob := h.newUser("alice"), h.newUser("bob")
	aliceSession, bobSession := h.newSession(alice.ID), h.newSession(bob.ID)
	h.ledgerRow(feedbackRequestID, alice.ID, time.Now(), 10, 10, 0)
	if _, err := h.pool.Exec(context.Background(),
		`INSERT INTO assistant_cards (id, request_id, user_id, kind, params, created_at) VALUES ($1, $2, $3, 'run', '{}', now())`,
		openedCardID, feedbackRequestID, alice.ID); err != nil {
		t.Fatalf("insert card: %v", err)
	}
	path := "/api/v1/assistant/cards/" + openedCardID + "/opened"

	if code := h.sessionSend(bobSession, http.MethodPost, path, nil).Code; code != http.StatusNotFound {
		t.Errorf("another person opening the card = %d, want 404", code)
	}
	if h.cardOpenedAt(openedCardID) != nil {
		t.Fatal("another person marked the card opened")
	}
	if code, _ := h.doRaw(http.MethodPost, path, h.adminToken, nil); code != http.StatusForbidden {
		t.Errorf("a token opening the card = %d, want 403", code)
	}
	if code := h.sessionSend(aliceSession, http.MethodPost, "/api/v1/assistant/cards/"+unknownRequestID+"/opened", nil).Code; code != http.StatusNotFound {
		t.Errorf("unknown card = %d, want 404", code)
	}
	if code := h.sessionSend(aliceSession, http.MethodPost, path, nil).Code; code != http.StatusNoContent {
		t.Fatalf("owner opening the card = %d, want 204", code)
	}
	first := h.cardOpenedAt(openedCardID)
	if first == nil {
		t.Fatal("the card was not marked opened")
	}
	time.Sleep(10 * time.Millisecond)
	if code := h.sessionSend(aliceSession, http.MethodPost, path, nil).Code; code != http.StatusNoContent {
		t.Fatalf("owner opening the card again = %d, want 204", code)
	}
	if second := h.cardOpenedAt(openedCardID); second == nil || !second.Equal(*first) {
		t.Fatalf("opened_at changed from %v to %v; it is set once", first, second)
	}
}
