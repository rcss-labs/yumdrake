package api

import (
	"context"
	"net/http"

	"github.com/rcss-labs/yumdrake/internal/auth"
)

// emergencyStartRequest is the body of POST /api/v1/runs/{id}/emergency-start.
type emergencyStartRequest struct {
	Reason string `json:"reason"`
}

// requestEmergencyStart serves POST /api/v1/runs/{id}/emergency-start: a person
// asks for the run to start outside its change windows.
func (s *server) requestEmergencyStart(w http.ResponseWriter, r *http.Request) {
	var req emergencyStartRequest
	if !decodeBody(w, r, &req) {
		return
	}
	s.doRunAction(w, r, func(ctx context.Context, p auth.Principal, runID int64) error {
		return s.Runs.RequestEmergencyStart(ctx, p, runID, req.Reason)
	})
}

// confirmEmergencyStart serves POST /api/v1/runs/{id}/emergency-start/confirm:
// a second person confirms. There is no body.
func (s *server) confirmEmergencyStart(w http.ResponseWriter, r *http.Request) {
	s.doRunAction(w, r, s.Runs.ConfirmEmergencyStart)
}
