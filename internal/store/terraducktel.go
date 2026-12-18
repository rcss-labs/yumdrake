package store

import "time"

// TerraDuckTelConnection is one row of terraducktel_connections, without its
// key. KeyHint is the last four characters of the key, for a masked display.
type TerraDuckTelConnection struct {
	ID              int64
	Name            string
	URL             string
	KeyHint         string
	AllowedLabels   []string
	PlanTimeout     time.Duration // whole seconds
	ApprovalTimeout time.Duration
	ApplyTimeout    time.Duration
	Version         int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
}
