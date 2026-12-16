package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/running"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

// VersionLister is implemented by *versions.Service.
type VersionLister interface {
	ForJob(ctx context.Context, job spec.Job, inv spec.Inventory, envName string) (versions.JobVersions, error)
	// ConfigBranches lists the env-config branches a run of the job can read in the environment.
	ConfigBranches(ctx context.Context, job spec.Job, inv spec.Inventory, envName string) (versions.JobConfigBranches, error)
}

// RunningReader is implemented by *running.Service.
type RunningReader interface {
	Matrix(ctx context.Context, inv spec.Inventory) (running.Matrix, error)
	MatrixFresh(ctx context.Context, inv spec.Inventory) (running.Matrix, error)
	ForService(ctx context.Context, inv spec.Inventory, name string) ([]running.Cell, error)
}

// connectionChecks records how reading an AWS account went, for the System
// health page. A failure to record is logged and never fails the read.
type connectionChecks struct {
	pool store.DBTX
	log  *slog.Logger
}

func (c connectionChecks) OK(ctx context.Context, kind, ref string, at time.Time) {
	if err := store.RecordConnectionOK(ctx, c.pool, kind, ref, at); err != nil {
		c.log.Warn("could not record a connection check", "kind", kind, "ref", ref, "error", err.Error())
	}
}

func (c connectionChecks) Error(ctx context.Context, kind, ref, code string, at time.Time) {
	if err := store.RecordConnectionError(ctx, c.pool, kind, ref, code, at); err != nil {
		c.log.Warn("could not record a connection check", "kind", kind, "ref", ref, "error", err.Error())
	}
}

// versionsContext is what the version routes share: the job source of the
// path, its last good definition, the inventory and the environment of the
// query. ok is false once the answer is written.
func (s *server) versionsContext(w http.ResponseWriter, r *http.Request) (source store.JobSource, job spec.Job, inventory spec.Inventory, envName string, ok bool) {
	source, ok = s.jobFromPath(w, r)
	if !ok {
		return
	}
	ok = false
	envName = r.URL.Query().Get("environment")
	if envName == "" {
		invalid(w, "environment is required")
		return
	}
	if s.Versions == nil {
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "version lists are not available")
		return
	}
	_, inventory, _, active, err := s.inventoryView(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !active || len(source.LastGood) == 0 {
		writeError(w, http.StatusConflict, codeConflict, "the job or the inventory has no valid definition yet")
		return
	}
	if _, known := inventory.Environment(envName); !known {
		invalid(w, "unknown environment")
		return
	}
	if err := json.Unmarshal(source.LastGood, &job); err != nil {
		s.internalError(w, r, err)
		return
	}
	return source, job, inventory, envName, true
}

// getJobVersions answers GET /api/v1/jobs/{id}/versions?environment=<name>:
// the image versions each service of the job's groups can be deployed at.
func (s *server) getJobVersions(w http.ResponseWriter, r *http.Request) {
	source, job, inventory, envName, ok := s.versionsContext(w, r)
	if !ok {
		return
	}
	result, err := s.Versions.ForJob(r.Context(), job, inventory, envName)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	var annotation engine.RequiresAnnotation
	if s.Runs != nil && len(job.Requires) > 0 {
		annotation, err = s.Runs.RequiresVerdicts(r.Context(), s.Pool, job, source.ID, envName, inventory, listedTags(result))
		if err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, annotateVersions(result, annotation))
}

// getJobConfigBranches answers GET /api/v1/jobs/{id}/config-branches?environment=<name>:
// for each group with env files, the branches of the repositories they are
// read from, which a run can choose instead of the branch named like the version.
// The list exists for people starting a run, so it needs the permission
// createRun checks: run on the job's folder, in the environment and its label.
func (s *server) getJobConfigBranches(w http.ResponseWriter, r *http.Request) {
	source, job, inventory, envName, ok := s.versionsContext(w, r)
	if !ok {
		return
	}
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	environment, _ := inventory.Environment(envName) // versionsContext checked that it exists
	if !principal.Can(auth.Run, auth.Target{Label: environment.Label, Environment: envName, FolderID: source.FolderID}) {
		forbidden(w)
		return
	}
	result, err := s.Versions.ConfigBranches(r.Context(), job, inventory, envName)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// jobVersionsResponse is the body of GET /api/v1/jobs/{id}/versions.
type jobVersionsResponse struct {
	Groups        map[string]versions.GroupVersions `json:"groups"`
	RequiresNotes []string                          `json:"requires_notes"`
}

// listedTags gives, for each service, the tags listed for it across all groups.
func listedTags(result versions.JobVersions) map[string][]string {
	tags := map[string][]string{}
	for _, group := range result.Groups {
		for service, listed := range group.Services {
			for _, version := range listed {
				tags[service] = append(tags[service], version.Tag)
			}
		}
	}
	return tags
}

// annotateVersions builds the response from a cached listing without changing
// it: each service's list is copied before a verdict is set on its copy.
// requires_notes is never null.
func annotateVersions(result versions.JobVersions, annotation engine.RequiresAnnotation) jobVersionsResponse {
	response := jobVersionsResponse{
		Groups:        make(map[string]versions.GroupVersions, len(result.Groups)),
		RequiresNotes: append([]string{}, annotation.Notes...),
	}
	for groupName, group := range result.Groups {
		copied := group
		copied.Services = make(map[string][]versions.Version, len(group.Services))
		for service, listed := range group.Services {
			annotated := make([]versions.Version, len(listed))
			copy(annotated, listed)
			for i := range annotated {
				if verdict, ok := annotation.Verdicts[service][annotated[i].Tag]; ok {
					annotated[i].Requires = &verdict
				}
			}
			copied.Services[service] = annotated
		}
		response.Groups[groupName] = copied
	}
	return response
}

func (s *server) versionRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/versions/running", auth.View, s.getRunningVersions},
	}
}

// getRunningVersions answers GET /api/v1/versions/running: the version each
// service runs in each environment. ?refresh=1 reads AWS again instead of the
// cache, and needs manage_connections.
func (s *server) getRunningVersions(w http.ResponseWriter, r *http.Request) {
	refresh := r.URL.Query().Get("refresh") == "1"
	if refresh {
		principal, ok := PrincipalFrom(r.Context())
		if !ok {
			unauthorized(w)
			return
		}
		if !principal.Can(auth.ManageConnections, auth.Target{}) {
			writeError(w, http.StatusForbidden, codeForbidden, "you do not have permission to do this")
			return
		}
	}
	if s.Running == nil {
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "running versions are not available")
		return
	}
	_, inventory, _, active, err := s.inventoryView(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !active {
		writeError(w, http.StatusConflict, codeConflict, "the inventory has no valid definition yet")
		return
	}
	read := s.Running.Matrix
	if refresh {
		read = s.Running.MatrixFresh
	}
	matrix, err := read(r.Context(), inventory)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, matrix)
}
