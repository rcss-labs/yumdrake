package api

import (
	"context"
	"net/http"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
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
	// NextOpensAt is the soonest opening of an applying window; null when open
	// (by a window) or when none opens within eight days.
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

var _ = calendarChangeWindowLimit // used by calendarChangeWindows (T4); remove this line then

func (s *server) listChangeWindows(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotImplemented, codeInternal, "not implemented yet") // T4
}

func (s *server) createChangeWindow(w http.ResponseWriter, r *http.Request) {
	var req changeWindowRequest
	if !decodeBody(w, r, &req) {
		return
	}
	writeError(w, http.StatusNotImplemented, codeInternal, "not implemented yet") // T4
}

func (s *server) updateChangeWindow(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotImplemented, codeInternal, "not implemented yet") // T4
}

func (s *server) deleteChangeWindow(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotImplemented, codeInternal, "not implemented yet") // T4
}

// calendarChangeWindows returns the bands of [from, to) for the calendar,
// filtered like the freezes. T4.
func (s *server) calendarChangeWindows(ctx context.Context, world scheduleWorld, from, to time.Time, environment, label string) (bands []calendarChangeWindowView, truncated bool, err error) {
	return []calendarChangeWindowView{}, false, nil
}
