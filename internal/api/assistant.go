package api

import (
	"net/http"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	defaultMaxAssistantTurns        = 50
	defaultMaxAssistantTurnsPerUser = 2
	defaultAssistantTurnTimeout     = 120 * time.Second
	defaultAssistantKeepAlive       = 15 * time.Second
)

// assistantRoutes are the routes of the AI assistant. Its handlers live in
// assistant_status.go, assistant_conversations.go, assistant_chat.go and
// assistant_admin.go. Without Deps.Assistant they answer 404.
func (s *server) assistantRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/assistant/status", auth.View, s.assistantStatus},
		{"POST /api/v1/assistant/chat", auth.View, s.assistantChat},
		{"POST /api/v1/assistant/palette", auth.View, s.assistantPalette},
		{"GET /api/v1/assistant/conversations", auth.View, s.listAssistantConversations},
		{"GET /api/v1/assistant/conversations/{id}", auth.View, s.getAssistantConversation},
		{"DELETE /api/v1/assistant/conversations/{id}", auth.View, s.deleteAssistantConversation},
		{"PUT /api/v1/assistant/requests/{id}/feedback", auth.View, s.putAssistantFeedback},
		{"POST /api/v1/assistant/cards/{id}/opened", auth.View, s.markAssistantCardOpened},
		{"GET /api/v1/admin/assistant", auth.ManageConnections, s.getAssistantSettings},
		{"PUT /api/v1/admin/assistant", auth.ManageConnections, s.putAssistantSettings},
		{"POST /api/v1/admin/assistant/test", auth.ManageConnections, s.testAssistantProvider},
		{"POST /api/v1/admin/assistant/prices/refresh", auth.ManageConnections, s.refreshAssistantPrices},
		{"GET /api/v1/admin/assistant/changes", auth.ManageConnections, s.getAssistantChanges},
		{"GET /api/v1/admin/assistant/usage", auth.ManageConnections, s.getAssistantUsage},
		{"GET /api/v1/admin/assistant/usage/people/{id}", auth.ManageConnections, s.getAssistantPersonUsage},
		{"GET /api/v1/admin/assistant/usage/groups/{id}", auth.ManageConnections, s.getAssistantGroupUsage},
		{"GET /api/v1/admin/assistant/activity", auth.ManageConnections, s.getAssistantActivity},
		{"GET /api/v1/admin/assistant/activity.csv", auth.ManageConnections, s.getAssistantActivityCSV},
	}
}

// assistantConfigured answers 404 and reports false when this orchestrator has
// no assistant service configured, so the assistant's routes look absent.
func (s *server) assistantConfigured(w http.ResponseWriter) bool {
	if s.Assistant == nil {
		notFound(w, "assistant")
		return false
	}
	return true
}

// assistantEnabled loads the assistant settings and answers 404 and reports
// false when an administrator has switched the assistant off.
func (s *server) assistantEnabled(w http.ResponseWriter, r *http.Request) (store.AssistantSettings, bool) {
	settings, err := store.LoadAssistantSettings(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return store.AssistantSettings{}, false
	}
	if !settings.Enabled {
		notFound(w, "assistant")
		return store.AssistantSettings{}, false
	}
	return settings, true
}

// assistantFeatureAllowed answers 403 assistant_feature_off and reports false when an administrator switched the
// feature off, or a tool it needs: then the turn is refused before anything is booked or sent.
func assistantFeatureAllowed(w http.ResponseWriter, settings store.AssistantSettings, feature string) bool {
	if on, _ := assistantproxy.FeatureState(settings.Features, feature); !on {
		writeError(w, http.StatusForbidden, codeAssistantFeatureOff, "This assistant feature is turned off by an admin.")
		return false
	}
	return true
}

// sessionOnly answers 403 and reports false unless the caller signed in with a
// browser session: the assistant is not reachable with a bearer token.
func sessionOnly(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		writeError(w, http.StatusForbidden, codeForbidden, "the assistant is used from a browser session")
		return principal, false
	}
	return principal, true
}
