package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	messageAssistantMayNotRead = "the assistant may not read this"
	messageAssistantEnded      = "this assistant request has ended"
	actionAssistantRead        = "assistant.read"
)

// assistantRunPatterns are the allowed routes about one run: the person's
// reach is checked against the run's target and the data policy against its label.
var assistantRunPatterns = map[string]bool{
	"GET /api/v1/runs/{id}":                true,
	"GET /api/v1/runs/{id}/log":            true,
	"GET /api/v1/runs/{id}/plan":           true,
	"GET /api/v1/runs/{id}/changes":        true,
	"GET /api/v1/runs/{id}/blockers":       true,
	"GET /api/v1/runs/{id}/step-approvals": true,
}

// assistantJobPatterns are the allowed routes about one job.
var assistantJobPatterns = map[string]bool{
	"GET /api/v1/jobs/{id}":                 true,
	"GET /api/v1/jobs/{id}/versions":        true,
	"GET /api/v1/jobs/{id}/triggers":        true,
	"GET /api/v1/jobs/{id}/triggers/{name}": true,
}

// assistantServiceEnvPatterns are the allowed live reads of one service in one
// environment (the environment query parameter): the person's reach is checked
// against the environment and its label, and the data policy against the label.
var assistantServiceEnvPatterns = map[string]bool{
	"GET /api/v1/services/{name}/live/health":        true,
	"GET /api/v1/services/{name}/live/stopped-tasks": true,
	"GET /api/v1/services/{name}/live/logs":          true,
}

// assistantLiveTools names the assistant tool behind each live route: the route is refused for the assistant
// while an administrator has that tool (or its category) switched off.
var assistantLiveTools = map[string]string{
	"GET /api/v1/services/{name}/live/health":        assistantproxy.ToolServiceHealth,
	"GET /api/v1/services/{name}/live/stopped-tasks": assistantproxy.ToolStoppedTasks,
	"GET /api/v1/services/{name}/live/logs":          assistantproxy.ToolServiceLogs,
}

// assistantGate is the one place that decides what the assistant's delegated
// token may read. Every route handler is wrapped with it, so a route added
// later is refused unless it is on assistantAllowed, and no handler learns
// about assistant principals. For any other principal it only calls next.
//
// For an assistant principal, in order: the pattern must be allow-listed; the
// assistant request must be open; the person must hold use_assistant on the
// run, job, or service environment asked about (view_logs too for the logs); the data policy of the run's label must allow the
// request's provider; the read is audited (a failed write answers 500, so
// nothing is served unrecorded). The method (GET and HEAD only) is checked
// earlier, in authenticate.
func (s *server) assistantGate(pattern string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := PrincipalFrom(r.Context())
		if !ok || principal.Via != auth.ViaAssistant {
			next.ServeHTTP(w, r)
			return
		}
		if !assistantAllowed[pattern] {
			writeError(w, http.StatusForbidden, codeForbidden, messageAssistantMayNotRead)
			return
		}
		ctx := r.Context()
		request, err := store.AssistantRequestByID(ctx, s.Pool, principal.AssistantRequestID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			writeError(w, http.StatusForbidden, codeForbidden, messageAssistantEnded)
			return
		case err != nil:
			s.internalError(w, r, err)
			return
		case request.EndedAt != nil || request.UserID != principal.UserID:
			writeError(w, http.StatusForbidden, codeForbidden, messageAssistantEnded)
			return
		}

		detail := map[string]any{"request": request.ID, "method": r.Method, "route": pattern, "provider": request.Provider}
		var targetType, targetID string
		switch {
		case assistantRunPatterns[pattern]:
			run, found := s.runFromPath(w, r)
			if !found {
				return
			}
			if !principal.Can(auth.UseAssistant, targetOfRun(run)) {
				forbidden(w)
				return
			}
			// view_logs is also what the log handler asks; checking it here keeps a read the person may not make out of the audit log.
			if pattern == "GET /api/v1/runs/{id}/log" && !principal.Can(auth.ViewLogs, targetOfRun(run)) {
				forbidden(w)
				return
			}
			settings, err := store.LoadAssistantSettings(ctx, s.Pool)
			if err != nil {
				s.internalError(w, r, err)
				return
			}
			send := assistantproxy.PolicyFor(settings.Policy, run.Label).Send
			if !assistantproxy.Allows(send, request.Provider) {
				writeError(w, http.StatusForbidden, codeDataPolicy, assistantproxy.Refusal(run.Label, send, request.Provider))
				return
			}
			detail["run_id"] = run.ID
			targetType, targetID = "run", fmt.Sprint(run.ID)
		case assistantJobPatterns[pattern]:
			job, found := s.jobFromPath(w, r)
			if !found {
				return
			}
			mayUse, err := s.assistantMayUseJob(r, principal, job)
			if err != nil {
				s.internalError(w, r, err)
				return
			}
			if !mayUse {
				forbidden(w)
				return
			}
			detail["job_id"] = job.ID
			targetType, targetID = "job", fmt.Sprint(job.ID)
		case assistantServiceEnvPatterns[pattern]:
			scope, refusal := s.liveScope(r)
			if refusal != nil {
				refusal.write(w, s, r)
				return
			}
			target := auth.Target{Label: scope.env.Label, Environment: scope.env.Name}
			if !principal.Can(auth.UseAssistant, target) {
				forbidden(w)
				return
			}
			if pattern == "GET /api/v1/services/{name}/live/logs" && !principal.Can(auth.ViewLogs, target) {
				forbidden(w)
				return
			}
			settings, err := store.LoadAssistantSettings(ctx, s.Pool)
			if err != nil {
				s.internalError(w, r, err)
				return
			}
			if slices.Contains(assistantproxy.DisabledTools(settings.Features), assistantLiveTools[pattern]) {
				writeError(w, http.StatusForbidden, codeAssistantFeatureOff, "This assistant feature is turned off by an admin.")
				return
			}
			send := assistantproxy.PolicyFor(settings.Policy, scope.env.Label).Send
			if !assistantproxy.Allows(send, request.Provider) {
				writeError(w, http.StatusForbidden, codeDataPolicy, assistantproxy.Refusal(scope.env.Label, send, request.Provider))
				return
			}
			detail["service"], detail["environment"], detail["label"] = scope.name, scope.env.Name, scope.env.Label
			targetType, targetID = "service", scope.name
		}

		event := audit.Event{Action: actionAssistantRead, TargetType: targetType, TargetID: targetID, Detail: detail}
		if err := audit.Record(ctx, s.Pool, &principal, s.Now(), event); err != nil {
			s.internalError(w, r, fmt.Errorf("record assistant read: %w", err))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// assistantMayUseJob reports whether the person holds use_assistant for the
// job: for at least one environment the job offers (those whose label the job
// allows). A job whose environments cannot be resolved needs a grant that does
// not limit the label or environment and whose folder scope covers the job's.
func (s *server) assistantMayUseJob(r *http.Request, principal auth.Principal, job store.JobSource) (bool, error) {
	world, err := s.loadScheduleWorld(r.Context())
	if err != nil {
		return false, err
	}
	var declared spec.Job
	if len(job.LastGood) > 0 {
		if err := json.Unmarshal(job.LastGood, &declared); err != nil {
			declared = spec.Job{}
		}
	}
	environments := make([]string, 0, len(world.labels))
	for environment, label := range world.labels {
		for _, allowed := range declared.Labels {
			if label == allowed {
				environments = append(environments, environment)
				break
			}
		}
	}
	sort.Strings(environments)
	for _, environment := range environments {
		target := auth.Target{Label: world.labels[environment], Environment: environment, FolderID: job.FolderID}
		if principal.Can(auth.UseAssistant, target) {
			return true, nil
		}
	}
	if len(environments) > 0 {
		return false, nil
	}
	return principal.CanSomewhere(auth.UseAssistant) && principal.Can(auth.UseAssistant, auth.Target{FolderID: job.FolderID}), nil
}
