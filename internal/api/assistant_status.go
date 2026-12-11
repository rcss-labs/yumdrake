package api

import "net/http"

// assistantStatus is a stub until its task replaces it: the route answers 404.
func (s *server) assistantStatus(w http.ResponseWriter, _ *http.Request) {
	notFound(w, "assistant route")
}
