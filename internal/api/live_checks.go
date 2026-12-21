package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/livecheck"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// LiveChecker is implemented by *livecheck.Service.
type LiveChecker interface {
	Health(ctx context.Context, t livecheck.Target) (livecheck.Health, error)
	StoppedTasks(ctx context.Context, t livecheck.Target) (livecheck.StoppedTasks, error)
	Logs(ctx context.Context, t livecheck.Target, q livecheck.LogQuery) (livecheck.LogResult, error)
}

// liveScope is the service and environment a live read is about, resolved
// from the path and the environment query parameter.
type liveScope struct {
	name  string
	env   spec.Environment
	block spec.ServiceEnv
}

// liveRefusal is a refusal to resolve a scope: a bad request, a missing thing
// or a failure.
type liveRefusal struct {
	status        int
	code, message string
	err           error // an internal failure; the message is generic
}

func (l *liveRefusal) write(w http.ResponseWriter, s *server, r *http.Request) {
	if l.err != nil {
		s.internalError(w, r, l.err)
		return
	}
	writeError(w, l.status, l.code, l.message)
}

// liveScope resolves {name} and ?environment= against the active inventory.
// The gate and the handlers share it, so both refuse the same way.
func (s *server) liveScope(r *http.Request) (liveScope, *liveRefusal) {
	return s.liveScopeOf(r.Context(), r.PathValue("name"), r.URL.Query().Get("environment"))
}

// liveScopeOf resolves a service and an environment name against the active inventory.
func (s *server) liveScopeOf(ctx context.Context, name, envName string) (liveScope, *liveRefusal) {
	if envName == "" {
		return liveScope{}, &liveRefusal{status: http.StatusBadRequest, code: codeInvalid, message: "environment is required"}
	}
	_, inventory, _, active, err := s.inventoryView(ctx)
	if err != nil {
		return liveScope{}, &liveRefusal{err: err}
	}
	entry, found := inventory.Services[name]
	if !active || !found {
		return liveScope{}, &liveRefusal{status: http.StatusNotFound, code: codeNotFound, message: "service not found"}
	}
	block, inService := entry.Environments[envName]
	for _, env := range inventory.Environments {
		if env.Name == envName && inService {
			return liveScope{name: name, env: env, block: block}, nil
		}
	}
	return liveScope{}, &liveRefusal{status: http.StatusNotFound, code: codeNotFound, message: "environment not found for this service"}
}

// The three answers: the service and environment asked about, then the result inline.
type (
	liveHealthResponse struct {
		liveHeader
		livecheck.Health
	}
	liveStoppedTasksResponse struct {
		liveHeader
		livecheck.StoppedTasks
	}
	liveLogsResponse struct {
		liveHeader
		livecheck.LogResult
	}
)

type liveHeader struct {
	Service     string `json:"service"`
	Environment string `json:"environment"`
	Label       string `json:"label"`
}

func (sc liveScope) header() liveHeader {
	return liveHeader{Service: sc.name, Environment: sc.env.Name, Label: sc.env.Label}
}

func (sc liveScope) target() livecheck.Target {
	return livecheck.Target{Service: sc.name, Account: sc.env.AWSAccount, Env: sc.block}
}

// liveStart resolves the scope and the reader for a live handler; false means
// the answer was written.
func (s *server) liveStart(w http.ResponseWriter, r *http.Request) (liveScope, bool) {
	if s.LiveChecks == nil {
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "live checks are not available")
		return liveScope{}, false
	}
	scope, refusal := s.liveScope(r)
	if refusal != nil {
		refusal.write(w, s, r)
		return liveScope{}, false
	}
	return scope, true
}

// liveFailed answers a read that ended with an error rather than a result.
func (s *server) liveFailed(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, livecheck.ErrBadQuery) {
		invalid(w, err.Error())
		return
	}
	s.internalError(w, r, err)
}

// getLiveHealth answers GET /api/v1/services/{name}/live/health.
func (s *server) getLiveHealth(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.liveStart(w, r)
	if !ok {
		return
	}
	health, err := s.LiveChecks.Health(r.Context(), scope.target())
	if err != nil {
		s.liveFailed(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, liveHealthResponse{scope.header(), health})
}

// getLiveStoppedTasks answers GET /api/v1/services/{name}/live/stopped-tasks.
func (s *server) getLiveStoppedTasks(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.liveStart(w, r)
	if !ok {
		return
	}
	stopped, err := s.LiveChecks.StoppedTasks(r.Context(), scope.target())
	if err != nil {
		s.liveFailed(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, liveStoppedTasksResponse{scope.header(), stopped})
}

// getLiveLogs answers GET /api/v1/services/{name}/live/logs?environment=&minutes=&limit=&errors_only=&q=.
// Reading logs needs view_logs on the environment, for a person and for the
// assistant acting for one.
func (s *server) getLiveLogs(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.liveStart(w, r)
	if !ok {
		return
	}
	if principal, found := PrincipalFrom(r.Context()); !found || !principal.Can(auth.ViewLogs, auth.Target{Label: scope.env.Label, Environment: scope.env.Name}) {
		forbidden(w)
		return
	}
	query := r.URL.Query()
	var q livecheck.LogQuery
	var err error
	if raw := query.Get("minutes"); raw != "" {
		if q.Minutes, err = strconv.Atoi(raw); err != nil {
			invalid(w, "minutes must be a whole number")
			return
		}
	}
	if raw := query.Get("limit"); raw != "" {
		if q.Lines, err = strconv.Atoi(raw); err != nil {
			invalid(w, "limit must be a whole number")
			return
		}
	}
	if raw := query.Get("errors_only"); raw != "" {
		if q.ErrorsOnly, err = strconv.ParseBool(raw); err != nil {
			invalid(w, "errors_only must be true or false")
			return
		}
	}
	q.Match = query.Get("q")
	if q, err = q.Normalize(); err != nil {
		s.liveFailed(w, r, err)
		return
	}
	logs, err := s.LiveChecks.Logs(r.Context(), scope.target(), q)
	if err != nil {
		s.liveFailed(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, liveLogsResponse{scope.header(), logs})
}
