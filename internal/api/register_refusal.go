package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/rcss-labs/yumdrake/internal/audit"
)

// refusalRecorder passes a response through and remembers its status and the
// error message of the body, so a refused registration can be audited with the
// answer the caller got.
type refusalRecorder struct {
	http.ResponseWriter
	status int
	reason string
}

// Unwrap lets http.ResponseController reach the writer underneath.
func (rr *refusalRecorder) Unwrap() http.ResponseWriter { return rr.ResponseWriter }

func (rr *refusalRecorder) WriteHeader(status int) {
	if rr.status == 0 {
		rr.status = status
	}
	rr.ResponseWriter.WriteHeader(status)
}

func (rr *refusalRecorder) Write(p []byte) (int, error) {
	if rr.status == 0 {
		rr.status = http.StatusOK
	}
	if rr.reason == "" && rr.status >= 400 {
		var body errorBody
		if json.Unmarshal(p, &body) == nil {
			rr.reason = body.Error.Message
		}
	}
	return rr.ResponseWriter.Write(p)
}

// isRegisterRefusal tells the answers that refuse a registration (the request
// was understood and nothing was stored) from failures, which are not audited.
func isRegisterRefusal(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusForbidden, http.StatusConflict, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

// auditRegisterRefusal records a refused job registration. Its failure is
// logged and never changes the answer.
func (s *server) auditRegisterRefusal(r *http.Request, req sourceRequest, jobID string, status int, reason string) {
	principal, _ := PrincipalFrom(r.Context())
	detail := map[string]any{
		"repo":   truncate(req.Repo, maxRefusalTextLength),
		"branch": truncate(req.Branch, maxRefusalTextLength),
		"path":   truncate(req.Path, maxRefusalTextLength),
		"status": status,
		"reason": truncate(reason, maxRefusalTextLength),
	}
	if jobID != "" {
		detail["job_id"] = truncate(jobID, maxRefusalTextLength)
	}
	err := audit.Record(context.WithoutCancel(r.Context()), s.Pool, &principal, s.Now(), audit.Event{
		Action: "job.register_refused", TargetType: "job_source", Detail: detail})
	if err != nil {
		s.Log.Error("audit refused job registration", "status", status, "error", err.Error())
	}
}

const maxRefusalTextLength = 500
