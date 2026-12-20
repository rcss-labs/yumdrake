package api

import (
	"errors"
	"net/http"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// assistantFeedbackBody is the rating of an answer: 1 helpful, -1 not helpful, null to take the rating back.
type assistantFeedbackBody struct {
	Feedback *int `json:"feedback"`
}

// putAssistantFeedback stores the caller's rating of one of their own answers. Another person's request, an unknown
// one and a malformed id all answer 404.
func (s *server) putAssistantFeedback(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.conversationCaller(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		notFound(w, "request")
		return
	}
	var body assistantFeedbackBody
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Feedback != nil && *body.Feedback != 1 && *body.Feedback != -1 {
		invalid(w, "feedback is 1, -1 or null")
		return
	}
	switch err := store.SetAssistantFeedback(r.Context(), s.Pool, id, principal.UserID, body.Feedback); {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "request")
	case err != nil:
		s.internalError(w, r, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// markAssistantCardOpened records that the caller opened one of their own cards to review it. The first opening is
// kept; asking again changes nothing.
func (s *server) markAssistantCardOpened(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.conversationCaller(w, r)
	if !ok {
		return
	}
	switch err := store.MarkAssistantCardOpened(r.Context(), s.Pool, r.PathValue("id"), principal.UserID, s.Now()); {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "card")
	case err != nil:
		s.internalError(w, r, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
