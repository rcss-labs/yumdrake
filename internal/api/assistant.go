package api

import (
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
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
		{"GET /api/v1/assistant/conversations", auth.View, s.listAssistantConversations},
		{"GET /api/v1/assistant/conversations/{id}", auth.View, s.getAssistantConversation},
		{"DELETE /api/v1/assistant/conversations/{id}", auth.View, s.deleteAssistantConversation},
		{"GET /api/v1/admin/assistant", auth.ManageConnections, s.getAssistantSettings},
		{"PUT /api/v1/admin/assistant", auth.ManageConnections, s.putAssistantSettings},
		{"POST /api/v1/admin/assistant/test", auth.ManageConnections, s.testAssistantProvider},
	}
}
