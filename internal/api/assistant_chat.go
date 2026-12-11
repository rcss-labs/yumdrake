package api

import "net/http"

// assistantChat is a stub until its task replaces it: the route answers 404.
func (s *server) assistantChat(w http.ResponseWriter, _ *http.Request) {
	notFound(w, "assistant route")
}
