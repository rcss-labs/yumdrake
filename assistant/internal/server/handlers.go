package server

import "net/http"

// Stubs: A23 replaces these with the conversation, test and info handlers.
func notImplemented(w http.ResponseWriter, _ *http.Request) {
	http.Error(w, "not implemented", http.StatusNotImplemented)
}

func (s *Server) listConversations(w http.ResponseWriter, r *http.Request)  { notImplemented(w, r) }
func (s *Server) getConversation(w http.ResponseWriter, r *http.Request)    { notImplemented(w, r) }
func (s *Server) deleteConversation(w http.ResponseWriter, r *http.Request) { notImplemented(w, r) }
func (s *Server) deleteUserConversations(w http.ResponseWriter, r *http.Request) {
	notImplemented(w, r)
}
func (s *Server) test(w http.ResponseWriter, r *http.Request) { notImplemented(w, r) }
func (s *Server) info(w http.ResponseWriter, r *http.Request) { notImplemented(w, r) }
