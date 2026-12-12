package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/changewindow"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Change windows: every person who may view reads them (the plan and the
// calendar show them anyway); only a global administrator changes them. The
// admin routes carry manage_connections, like the other settings, and the
// handlers refuse anyone who is not Admin on top.
func (s *server) changeWindowRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/change-windows", auth.View, s.listChangeWindows},
		{"POST /api/v1/admin/change-windows", auth.ManageConnections, s.createChangeWindow},
		{"PUT /api/v1/admin/change-windows/{id}", auth.ManageConnections, s.updateChangeWindow},
		{"DELETE /api/v1/admin/change-windows/{id}", auth.ManageConnections, s.deleteChangeWindow},
	}
}

// changeWindowView is one change window as the API shows it.
type changeWindowView struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Environment string `json:"environment"` // "" when the window names a label
	Label       string `json:"label"`       // "" when the window names an environment
	// Weekdays are 0 (Sunday) to 6 (Saturday), as schedules use them.
	Weekdays []int  `json:"weekdays"`
	Start    string `json:"start"` // HH:MM
	End      string `json:"end"`   // HH:MM, or 24:00
	Timezone string `json:"timezone"`
	Enabled  bool   `json:"enabled"`
	// Description is the timing in words, such as "Tue-Thu 09:00-16:00 Europe/Berlin".
	Description string `json:"description"`
	// OpenNow is whether the window is open at the time of the answer (false when disabled).
	OpenNow bool `json:"open_now"`
	// NextOpensAt is the start of the next open span; null when open now or disabled.
	NextOpensAt   *time.Time `json:"next_opens_at"`
	CreatedByName string     `json:"created_by_name"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type changeWindowListResponse struct {
	Windows []changeWindowView `json:"windows"`
}

// changeWindowRequest is the body of POST and PUT. Exactly one of
// environment and label is set. Enabled defaults to true when absent.
type changeWindowRequest struct {
	Name        string `json:"name"`
	Environment string `json:"environment"`
	Label       string `json:"label"`
	Weekdays    []int  `json:"weekdays"`
	Start       string `json:"start"`
	End         string `json:"end"`
	Timezone    string `json:"timezone"`
	Enabled     *bool  `json:"enabled"`
}

// changeWindowStatusView says how the change windows stand for one run now:
// on the run detail and the plan. Null for a restore (windows do not apply).
type changeWindowStatusView struct {
	// Governed is true when at least one enabled window applies to the run's
	// environment or label.
	Governed bool `json:"governed"`
	// Open is true when the run may start now as far as windows go: not
	// governed, a window is open, or a confirmed emergency start lets it through.
	Open bool `json:"open"`
	// OpenByEmergencyStart is true when the windows are closed and only a
	// confirmed emergency start lets the run through.
	OpenByEmergencyStart bool `json:"open_by_emergency_start"`
	// NextOpensAt is the earliest the windows can let the run start (the latest
	// next opening among its closed environments); null when open, or when one
	// of them opens in none of the next eight days.
	NextOpensAt *time.Time `json:"next_opens_at"`
	// Windows are the windows that apply, by name.
	Windows []changeWindowRef `json:"windows"`
}

// changeWindowRef names a window where a status lists it.
type changeWindowRef struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// emergencyStartView is a run's emergency start request; null on the run
// detail when it has none.
type emergencyStartView struct {
	Reason          string     `json:"reason"`
	RequestedByName string     `json:"requested_by_name"`
	RequestedAt     time.Time  `json:"requested_at"`
	ConfirmedByName string     `json:"confirmed_by_name"` // "" until confirmed
	ConfirmedAt     *time.Time `json:"confirmed_at"`
}

// calendarChangeWindowView is one open span of an enabled window, as a band.
type calendarChangeWindowView struct {
	WindowID    int64     `json:"window_id"`
	Name        string    `json:"name"`
	Environment string    `json:"environment"`
	Label       string    `json:"label"`
	Description string    `json:"description"`
	StartsAt    time.Time `json:"starts_at"`
	EndsAt      time.Time `json:"ends_at"`
}

// calendarChangeWindowLimit bounds the window bands in one calendar answer;
// past it change_windows_truncated is set.
const calendarChangeWindowLimit = 1000

// changeWindowViewOf shapes a window for the API as of now.
func changeWindowViewOf(w changewindow.Window, createdByName string, now time.Time) changeWindowView {
	view := changeWindowView{
		ID: w.ID, Name: w.Name, Environment: w.Environment, Label: w.Label, Weekdays: weekdayInts(w.Weekdays),
		Start: w.Start, End: w.End, Timezone: w.Timezone, Enabled: w.Enabled,
		Description:   changewindow.Describe(w),
		OpenNow:       w.Enabled && w.OpenAt(now),
		CreatedByName: createdByName,
		CreatedAt:     w.CreatedAt.UTC(), UpdatedAt: w.UpdatedAt.UTC(),
	}
	if w.Enabled && !view.OpenNow {
		if next, ok := w.NextOpen(now); ok {
			at := next.UTC()
			view.NextOpensAt = &at
		}
	}
	return view
}

// weekdayInts returns the weekdays as numbers, [] (never nil) when there are none.
func weekdayInts(days []time.Weekday) []int {
	out := make([]int, 0, len(days))
	for _, d := range days {
		out = append(out, int(d))
	}
	return out
}

// windowFromRequest reads a request into a window; the caller validates it.
func windowFromRequest(req changeWindowRequest) changewindow.Window {
	days := make([]time.Weekday, 0, len(req.Weekdays))
	for _, d := range req.Weekdays {
		days = append(days, time.Weekday(d))
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	return changewindow.Window{
		Name: strings.TrimSpace(req.Name), Environment: strings.TrimSpace(req.Environment), Label: strings.TrimSpace(req.Label),
		Weekdays: days, Start: req.Start, End: req.End, Timezone: req.Timezone, Enabled: enabled,
	}
}

// checkWindowTarget returns what is wrong with the environment or label of a
// window, or "": an environment must be in the active inventory, a label must
// be a valid label.
func (s *server) checkWindowTarget(ctx context.Context, w changewindow.Window) (problem string, err error) {
	if w.Environment != "" {
		return s.unknownFreezeTarget(ctx, w.Environment, nil)
	}
	if w.Label != "" && !spec.ValidLabel(w.Label) {
		return fmt.Sprintf("unknown label %q", w.Label), nil
	}
	return "", nil
}

// validChangeWindow answers 400 and returns false when win cannot be stored.
func (s *server) validChangeWindow(w http.ResponseWriter, r *http.Request, win changewindow.Window) bool {
	if err := win.Validate(); err != nil {
		invalid(w, err.Error())
		return false
	}
	problem, err := s.checkWindowTarget(r.Context(), win)
	if err != nil {
		s.internalError(w, r, err)
		return false
	}
	if problem != "" {
		invalid(w, problem)
		return false
	}
	return true
}

// changeWindowDetail is the audit detail of a window as it was saved.
func changeWindowDetail(w changewindow.Window) map[string]any {
	return map[string]any{
		"name": w.Name, "environment": w.Environment, "label": w.Label, "weekdays": weekdayInts(w.Weekdays),
		"start": w.Start, "end": w.End, "timezone": w.Timezone, "enabled": w.Enabled,
	}
}

// writeChangeWindow answers with one window, its creator's name looked up.
func (s *server) writeChangeWindow(w http.ResponseWriter, r *http.Request, status int, win changewindow.Window) {
	name, err := s.personName(r.Context(), map[int64]string{}, win.CreatedBy)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, status, changeWindowViewOf(win, name, s.Now()))
}

func (s *server) listChangeWindows(w http.ResponseWriter, r *http.Request) {
	windows, err := store.ListChangeWindows(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	now := s.Now()
	names := map[int64]string{}
	out := changeWindowListResponse{Windows: make([]changeWindowView, 0, len(windows))}
	for _, win := range windows {
		name, err := s.personName(r.Context(), names, win.CreatedBy)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		out.Windows = append(out.Windows, changeWindowViewOf(win, name, now))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) createChangeWindow(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		forbidden(w)
		return
	}
	var req changeWindowRequest
	if !decodeBody(w, r, &req) {
		return
	}
	win := windowFromRequest(req)
	if !s.validChangeWindow(w, r, win) {
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	win.CreatedBy = principal.UserID
	var created changewindow.Window
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		created, err = store.CreateChangeWindow(ctx, tx, win)
		return audit.Event{Action: "change_window.create", TargetType: "change_window", TargetID: idString(created.ID),
			Detail: changeWindowDetail(created)}, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "change window")
		return
	}
	s.writeChangeWindow(w, r, http.StatusCreated, created)
}

func (s *server) updateChangeWindow(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		forbidden(w)
		return
	}
	id, ok := pathID(r)
	if !ok {
		notFound(w, "change window")
		return
	}
	var req changeWindowRequest
	if !decodeBody(w, r, &req) {
		return
	}
	win := windowFromRequest(req)
	win.ID = id
	if !s.validChangeWindow(w, r, win) {
		return
	}
	var updated changewindow.Window
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		before, err := store.GetChangeWindow(ctx, tx, id)
		if err != nil {
			return audit.Event{}, err
		}
		updated, err = store.UpdateChangeWindow(ctx, tx, win)
		detail := changeWindowDetail(updated)
		detail["before"] = changeWindowDetail(before)
		return audit.Event{Action: "change_window.update", TargetType: "change_window", TargetID: idString(id), Detail: detail}, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "change window")
		return
	}
	s.writeChangeWindow(w, r, http.StatusOK, updated)
}

func (s *server) deleteChangeWindow(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		forbidden(w)
		return
	}
	id, ok := pathID(r)
	if !ok {
		notFound(w, "change window")
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		existing, err := store.GetChangeWindow(ctx, tx, id)
		if err != nil {
			return audit.Event{}, err
		}
		if err := store.DeleteChangeWindow(ctx, tx, id); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: "change_window.delete", TargetType: "change_window", TargetID: idString(id), Detail: map[string]any{
			"name": existing.Name, "environment": existing.Environment, "label": existing.Label,
		}}, nil
	})
	if err != nil {
		s.writeAccessError(w, r, err, "change window")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// windowMatchesFilter applies the calendar's environment and label filters to
// a window: an environment filter keeps windows on that environment or on its
// label, a label filter keeps windows on that label or on an environment with it.
func windowMatchesFilter(win changewindow.Window, world scheduleWorld, environment, label string) bool {
	matchesEnvironment := environment == "" || win.Environment == environment ||
		(win.Label != "" && win.Label == world.labels[environment])
	matchesLabel := label == "" || win.Label == label ||
		(win.Environment != "" && world.labels[win.Environment] == label)
	return matchesEnvironment && matchesLabel
}

// calendarChangeWindows returns the bands of [from, to) for the calendar,
// filtered like the freezes, and whether the limit cut some off.
func (s *server) calendarChangeWindows(ctx context.Context, world scheduleWorld, from, to time.Time, environment, label string) (bands []calendarChangeWindowView, truncated bool, err error) {
	windows, err := store.ListChangeWindows(ctx, s.Pool)
	if err != nil {
		return nil, false, err
	}
	bands = []calendarChangeWindowView{}
	for _, win := range windows {
		if !win.Enabled || !windowMatchesFilter(win, world, environment, label) {
			continue
		}
		description := changewindow.Describe(win)
		for _, span := range win.Intervals(from, to) {
			bands = append(bands, calendarChangeWindowView{
				WindowID: win.ID, Name: win.Name, Environment: win.Environment, Label: win.Label,
				Description: description, StartsAt: span.Start, EndsAt: span.End,
			})
		}
	}
	slices.SortFunc(bands, func(a, b calendarChangeWindowView) int {
		if c := a.StartsAt.Compare(b.StartsAt); c != 0 {
			return c
		}
		return cmp.Compare(a.WindowID, b.WindowID)
	})
	if len(bands) > calendarChangeWindowLimit {
		return bands[:calendarChangeWindowLimit], true, nil
	}
	return bands, false, nil
}
