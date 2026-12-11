package api

import "net/http"

// listAssistantConversations is a stub until its task replaces it: the route answers 404.
func (s *server) listAssistantConversations(w http.ResponseWriter, _ *http.Request) {
	notFound(w, "assistant route")
}

// getAssistantConversation is a stub until its task replaces it: the route answers 404.
func (s *server) getAssistantConversation(w http.ResponseWriter, _ *http.Request) {
	notFound(w, "assistant route")
}

// deleteAssistantConversation is a stub until its task replaces it: the route answers 404.
func (s *server) deleteAssistantConversation(w http.ResponseWriter, _ *http.Request) {
	notFound(w, "assistant route")
}
