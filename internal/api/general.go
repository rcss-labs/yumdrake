package api

import (
	"context"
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

func (s *server) putGeneral(w http.ResponseWriter, r *http.Request) {
	var req store.GeneralSettings
	if !decodeBody(w, r, &req) {
		return
	}
	req.DefaultTimezone = strings.TrimSpace(req.DefaultTimezone)
	if req.WeekStart != store.WeekStartSunday && req.WeekStart != store.WeekStartMonday {
		invalid(w, "week_start must be sunday or monday")
		return
	}
	if req.DefaultTimezone == "" {
		invalid(w, "default_timezone is required")
		return
	}
	if _, err := time.LoadLocation(req.DefaultTimezone); err != nil {
		invalid(w, "default_timezone is not a known time zone")
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		if err := store.SaveGeneralSettings(ctx, tx, req); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{
			Action: "settings.general.update", TargetType: "settings", TargetID: "general",
			Detail: map[string]any{"week_start": req.WeekStart, "default_timezone": req.DefaultTimezone},
		}, nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.getGeneral(w, r)
}
