package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rcss-labs/yumdrake/internal/changewindow"
)

const changeWindowColumns = `id, name, environment, label, weekdays, start_time, end_time, timezone, enabled, created_by, created_at, updated_at`

func scanChangeWindow(r rowScanner) (changewindow.Window, error) {
	var w changewindow.Window
	var weekdays []int16
	err := r.Scan(&w.ID, &w.Name, &w.Environment, &w.Label, &weekdays, &w.Start, &w.End, &w.Timezone, &w.Enabled,
		&w.CreatedBy, &w.CreatedAt, &w.UpdatedAt)
	w.Weekdays = make([]time.Weekday, len(weekdays))
	for i, d := range weekdays {
		w.Weekdays[i] = time.Weekday(d)
	}
	return w, err
}

func weekdayColumn(days []time.Weekday) []int16 {
	out := make([]int16, len(days))
	for i, d := range days {
		out[i] = int16(d) //nolint:gosec // a weekday is 0 to 6; Validate and the table's check refuse anything else
	}
	return out
}

// ListChangeWindows returns every change window, enabled or not, by name and then id.
func ListChangeWindows(ctx context.Context, db DBTX) ([]changewindow.Window, error) {
	rows, err := db.Query(ctx, "SELECT "+changeWindowColumns+" FROM change_windows ORDER BY name, id")
	if err != nil {
		return nil, fmt.Errorf("list change windows: %w", mapError(err))
	}
	defer rows.Close()
	windows := []changewindow.Window{}
	for rows.Next() {
		w, err := scanChangeWindow(rows)
		if err != nil {
			return nil, fmt.Errorf("list change windows: %w", mapError(err))
		}
		windows = append(windows, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list change windows: %w", mapError(err))
	}
	return windows, nil
}

// GetChangeWindow returns the window with the id, or ErrNotFound.
func GetChangeWindow(ctx context.Context, db DBTX, id int64) (changewindow.Window, error) {
	w, err := scanChangeWindow(db.QueryRow(ctx, "SELECT "+changeWindowColumns+" FROM change_windows WHERE id = $1", id))
	if err != nil {
		return changewindow.Window{}, fmt.Errorf("get change window: %w", mapError(err))
	}
	return w, nil
}

// CreateChangeWindow stores w (its ID, CreatedAt and UpdatedAt are ignored).
// The caller validates it; the table's checks are the second line. A broken
// row is ErrInvalid.
func CreateChangeWindow(ctx context.Context, tx DBTX, w changewindow.Window) (changewindow.Window, error) {
	got, err := scanChangeWindow(tx.QueryRow(ctx,
		`INSERT INTO change_windows (name, environment, label, weekdays, start_time, end_time, timezone, enabled, created_by)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) RETURNING `+changeWindowColumns,
		w.Name, w.Environment, w.Label, weekdayColumn(w.Weekdays), w.Start, w.End, w.Timezone, w.Enabled, w.CreatedBy))
	if err != nil {
		return changewindow.Window{}, fmt.Errorf("create change window: %w", mapError(err))
	}
	return got, nil
}

// UpdateChangeWindow replaces every field of the window w.ID but its creator
// and creation time, and sets updated_at to now. ErrNotFound when there is no
// such window.
func UpdateChangeWindow(ctx context.Context, tx DBTX, w changewindow.Window) (changewindow.Window, error) {
	got, err := scanChangeWindow(tx.QueryRow(ctx,
		`UPDATE change_windows SET name = $2, environment = $3, label = $4, weekdays = $5, start_time = $6,
		 end_time = $7, timezone = $8, enabled = $9, updated_at = now()
		 WHERE id = $1 RETURNING `+changeWindowColumns,
		w.ID, w.Name, w.Environment, w.Label, weekdayColumn(w.Weekdays), w.Start, w.End, w.Timezone, w.Enabled))
	if err != nil {
		return changewindow.Window{}, fmt.Errorf("update change window: %w", mapError(err))
	}
	return got, nil
}

// DeleteChangeWindow removes the window. ErrNotFound when there is no such window.
func DeleteChangeWindow(ctx context.Context, tx DBTX, id int64) error {
	tag, err := tx.Exec(ctx, "DELETE FROM change_windows WHERE id = $1", id)
	if err != nil {
		return fmt.Errorf("delete change window: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("delete change window: %w", ErrNotFound)
	}
	return nil
}

// EmergencyStart is one run's request to start outside its change windows:
// asked by one person with a reason, confirmed by a second.
type EmergencyStart struct {
	RunID       int64
	RequestedBy int64
	Reason      string
	RequestedAt time.Time
	ConfirmedBy *int64
	ConfirmedAt *time.Time
}

// Confirmed reports whether a second person confirmed the request.
func (e EmergencyStart) Confirmed() bool { return e.ConfirmedAt != nil }

const emergencyStartColumns = `run_id, requested_by, reason, requested_at, confirmed_by, confirmed_at`

func scanEmergencyStart(r rowScanner) (EmergencyStart, error) {
	var e EmergencyStart
	err := r.Scan(&e.RunID, &e.RequestedBy, &e.Reason, &e.RequestedAt, &e.ConfirmedBy, &e.ConfirmedAt)
	return e, err
}

// RequestEmergencyStart stores the request. ErrDuplicate when the run already
// has one; ErrInvalid when the reason is empty or longer than 300 characters.
func RequestEmergencyStart(ctx context.Context, tx DBTX, e EmergencyStart) (EmergencyStart, error) {
	got, err := scanEmergencyStart(tx.QueryRow(ctx,
		`INSERT INTO emergency_starts (run_id, requested_by, reason, requested_at) VALUES ($1, $2, $3, $4)
		 RETURNING `+emergencyStartColumns, e.RunID, e.RequestedBy, e.Reason, dbTime(e.RequestedAt)))
	if err != nil {
		return EmergencyStart{}, fmt.Errorf("request emergency start: %w", mapError(err))
	}
	return got, nil
}

// GetEmergencyStart returns the run's request; found is false when it has none.
func GetEmergencyStart(ctx context.Context, db DBTX, runID int64) (e EmergencyStart, found bool, err error) {
	e, err = scanEmergencyStart(db.QueryRow(ctx, "SELECT "+emergencyStartColumns+" FROM emergency_starts WHERE run_id = $1", runID))
	if err != nil {
		if mapped := mapError(err); errors.Is(mapped, ErrNotFound) {
			return EmergencyStart{}, false, nil
		}
		return EmergencyStart{}, false, fmt.Errorf("get emergency start: %w", mapError(err))
	}
	return e, true, nil
}

// ConfirmEmergencyStart records the second person. ErrNotFound when the run
// has no unconfirmed request; ErrInvalid when by is the person who asked (the
// table refuses it too). The caller holds the run's row lock.
func ConfirmEmergencyStart(ctx context.Context, tx DBTX, runID, by int64, at time.Time) (EmergencyStart, error) {
	got, err := scanEmergencyStart(tx.QueryRow(ctx,
		`UPDATE emergency_starts SET confirmed_by = $2, confirmed_at = $3
		 WHERE run_id = $1 AND confirmed_at IS NULL RETURNING `+emergencyStartColumns, runID, by, dbTime(at)))
	if err != nil {
		return EmergencyStart{}, fmt.Errorf("confirm emergency start: %w", mapError(err))
	}
	return got, nil
}
