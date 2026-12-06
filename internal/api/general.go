package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func (s *server) generalRoutes() []routeDef {
	return []routeDef{
		// Every signed-in user reads it: the schedule screens need the week start and zone.
		{"GET /api/v1/settings/general", auth.View, s.getGeneral},
		{"PUT /api/v1/settings/general", auth.ManageConnections, s.putGeneral},
	}
}

func (s *server) getGeneral(w http.ResponseWriter, r *http.Request) {
	settings, err := store.LoadGeneralSettings(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

// checkGeneralSettings returns what is wrong with trimmed settings, or "" when
// they may be stored. The Add job defaults are optional.
func checkGeneralSettings(req store.GeneralSettings) string {
	switch {
	case req.WeekStart != store.WeekStartSunday && req.WeekStart != store.WeekStartMonday:
		return "week_start must be sunday or monday"
	case req.DefaultTimezone == "":
		return "default_timezone is required"
	}
	if _, err := time.LoadLocation(req.DefaultTimezone); err != nil {
		return "default_timezone is not a known time zone"
	}
	switch {
	case req.DefaultJobRepo != "" && !validRepo(req.DefaultJobRepo):
		return fmt.Sprintf("default_job_repo %q must look like owner/name", req.DefaultJobRepo)
	case strings.ContainsAny(req.DefaultJobBranch, " \t\r\n"):
		return "default_job_branch must not contain spaces"
	}
	return ""
}

func (s *server) putGeneral(w http.ResponseWriter, r *http.Request) {
	var req store.GeneralSettings
	if !decodeBody(w, r, &req) {
		return
	}
	req.DefaultTimezone = strings.TrimSpace(req.DefaultTimezone)
	req.DefaultJobRepo = strings.TrimSpace(req.DefaultJobRepo)
	req.DefaultJobBranch = strings.TrimSpace(req.DefaultJobBranch)
	if problem := checkGeneralSettings(req); problem != "" {
		invalid(w, problem)
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		if err := store.SaveGeneralSettings(ctx, tx, req); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{
			Action: "settings.general.update", TargetType: "settings", TargetID: "general",
			Detail: map[string]any{
				"week_start": req.WeekStart, "default_timezone": req.DefaultTimezone,
				"default_job_repo": req.DefaultJobRepo, "default_job_branch": req.DefaultJobBranch,
			},
		}, nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.getGeneral(w, r)
}
