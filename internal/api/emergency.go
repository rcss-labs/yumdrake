package api

import "net/http"

// emergencyStartRequest is the body of POST /api/v1/runs/{id}/emergency-start.
type emergencyStartRequest struct {
	Reason string `json:"reason"`
}

// requestEmergencyStart serves POST /api/v1/runs/{id}/emergency-start. T5.
func (s *server) requestEmergencyStart(w http.ResponseWriter, r *http.Request) {
	var req emergencyStartRequest
	if !decodeBody(w, r, &req) {
		return
	}
	writeError(w, http.StatusNotImplemented, codeInternal, "not implemented yet")
}

// confirmEmergencyStart serves POST /api/v1/runs/{id}/emergency-start/confirm. T5.
func (s *server) confirmEmergencyStart(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotImplemented, codeInternal, "not implemented yet")
}
