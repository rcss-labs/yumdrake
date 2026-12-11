package api

import "net/http"

// getAssistantSettings is a stub until its task replaces it: the route answers 404.
func (s *server) getAssistantSettings(w http.ResponseWriter, _ *http.Request) {
	notFound(w, "assistant route")
}

// putAssistantSettings is a stub until its task replaces it: the route answers 404.
func (s *server) putAssistantSettings(w http.ResponseWriter, _ *http.Request) {
	notFound(w, "assistant route")
}

// testAssistantProvider is a stub until its task replaces it: the route answers 404.
func (s *server) testAssistantProvider(w http.ResponseWriter, _ *http.Request) {
	notFound(w, "assistant route")
}
