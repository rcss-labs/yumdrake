package api

import "net/http"

func (s *server) getAssistantUsage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	writeError(w, http.StatusNotImplemented, "not_implemented", "not implemented")
}

func (s *server) getAssistantPersonUsage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	writeError(w, http.StatusNotImplemented, "not_implemented", "not implemented")
}

func (s *server) getAssistantGroupUsage(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	writeError(w, http.StatusNotImplemented, "not_implemented", "not implemented")
}

func (s *server) getAssistantActivity(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	writeError(w, http.StatusNotImplemented, "not_implemented", "not implemented")
}

func (s *server) getAssistantActivityCSV(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	writeError(w, http.StatusNotImplemented, "not_implemented", "not implemented")
}
