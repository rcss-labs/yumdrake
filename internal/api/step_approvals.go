package api

import (
	"errors"
	"net/http"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// stepApprovalRoutes are the endpoints of the approvals a run asks for in the
// middle of its run. Who may decide is the engine's to judge (it needs the
// run's target), so the decision routes need only view at the route.
func (s *server) stepApprovalRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/step-approvals", auth.View, s.listStepApprovals},
		{"GET /api/v1/runs/{id}/step-approvals", auth.View, s.listRunStepApprovals},
		{"POST /api/v1/step-approvals/{id}/approve", auth.View, s.approveStepApproval},
		{"POST /api/v1/step-approvals/{id}/reject", auth.View, s.rejectStepApproval},
	}
}

// stepApprovalListResponse wraps the list: the web and the command-line tool read "step_approvals".
type stepApprovalListResponse struct {
	StepApprovals []engine.StepApprovalView `json:"step_approvals"`
}

// nonNilStepApprovals keeps an empty list [] in the JSON, never null.
func nonNilStepApprovals(views []engine.StepApprovalView) []engine.StepApprovalView {
	if views == nil {
		return []engine.StepApprovalView{}
	}
	return views
}

// listStepApprovals lists the open mid-run approvals of runs the caller may view.
func (s *server) listStepApprovals(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	views, err := s.Runs.OpenStepApprovals(r.Context(), principal)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, stepApprovalListResponse{StepApprovals: nonNilStepApprovals(views)})
}

// listRunStepApprovals lists every mid-run approval of one run. The run is
// found the way the run detail finds it: an unknown run is a 404.
func (s *server) listRunStepApprovals(w http.ResponseWriter, r *http.Request) {
	run, ok := s.runFromPath(w, r)
	if !ok {
		return
	}
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	views, err := s.Runs.StepApprovalsOfRun(r.Context(), principal, run.ID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, stepApprovalListResponse{StepApprovals: nonNilStepApprovals(views)})
}

type stepApprovalDecision struct {
	Comment string `json:"comment"`
}

func (s *server) approveStepApproval(w http.ResponseWriter, r *http.Request) {
	s.decideStepApproval(w, r, true)
}
func (s *server) rejectStepApproval(w http.ResponseWriter, r *http.Request) {
	s.decideStepApproval(w, r, false)
}

// decideStepApproval answers 204: the store has no lookup of a request's run
// by id, so the changed request is not read back; the caller lists the run's
// approvals again.
func (s *server) decideStepApproval(w http.ResponseWriter, r *http.Request, approve bool) {
	var req stepApprovalDecision
	if !decodeBody(w, r, &req) {
		return
	}
	id, ok := pathID(r)
	if !ok {
		invalid(w, "the approval id must be a positive number")
		return
	}
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	if err := s.Runs.DecideStepApproval(r.Context(), principal, id, approve, req.Comment); err != nil {
		s.stepApprovalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) stepApprovalError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, engine.ErrForbidden):
		writeError(w, http.StatusForbidden, codeForbidden, errorMessageOf(err))
	case errors.Is(err, engine.ErrStepApprovalClosed), errors.Is(err, store.ErrAlreadyDecided):
		writeError(w, http.StatusConflict, codeConflict, errorMessageOf(err))
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "approval")
	case errors.Is(err, store.ErrInvalid):
		invalid(w, errorMessageOf(err))
	default:
		s.internalError(w, r, err)
	}
}
