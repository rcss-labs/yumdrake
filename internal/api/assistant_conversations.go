package api

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/auth"
)

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// conversationCaller runs the checks every conversation route makes before it
// calls the assistant: configured, enabled, and a browser session. It writes
// the refusal itself and reports false when the request must stop.
func (s *server) conversationCaller(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	if !s.assistantConfigured(w) {
		return auth.Principal{}, false
	}
	if _, ok := s.assistantEnabled(w, r); !ok {
		return auth.Principal{}, false
	}
	return sessionOnly(w, r)
}

// assistantProxyError answers an error from the assistant client: not found
// for ErrNotFound, 503 for ErrUnavailable, and the generic internal error otherwise.
func (s *server) assistantProxyError(w http.ResponseWriter, r *http.Request, err error, what string) {
	switch {
	case errors.Is(err, assistantproxy.ErrNotFound):
		notFound(w, what)
	case errors.Is(err, assistantproxy.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, codeAssistantUnavailable, "The assistant is not reachable. Try again shortly.")
	default:
		s.internalError(w, r, err)
	}
}

// listAssistantConversations answers the caller's own conversations, as the assistant gives them.
func (s *server) listAssistantConversations(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.conversationCaller(w, r)
	if !ok {
		return
	}
	body, err := s.Assistant.Conversations(r.Context(), principal.UserID)
	if err != nil {
		s.assistantProxyError(w, r, err, "conversation")
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// getAssistantConversation answers one of the caller's conversations; a malformed id is not found without asking the assistant.
func (s *server) getAssistantConversation(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.conversationCaller(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		notFound(w, "conversation")
		return
	}
	body, err := s.Assistant.Conversation(r.Context(), principal.UserID, id)
	if err != nil {
		s.assistantProxyError(w, r, err, "conversation")
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// deleteAssistantConversation removes one of the caller's conversations.
func (s *server) deleteAssistantConversation(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.conversationCaller(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !uuidPattern.MatchString(id) {
		notFound(w, "conversation")
		return
	}
	if err := s.Assistant.DeleteConversation(r.Context(), principal.UserID, id); err != nil {
		s.assistantProxyError(w, r, err, "conversation")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
