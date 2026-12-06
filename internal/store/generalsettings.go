package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const (
	generalSettingsKey = "general"

	WeekStartSunday = "sunday"
	WeekStartMonday = "monday"
)

// GeneralSettings are the instance-wide defaults an administrator sets.
type GeneralSettings struct {
	// WeekStart is the first day of the week: WeekStartSunday or WeekStartMonday.
	WeekStart string `json:"week_start"`
	// DefaultTimezone is the IANA zone a new schedule starts with.
	DefaultTimezone string `json:"default_timezone"`
	// DefaultJobRepo is the repository ("owner/name") the Add job form starts with; empty for none.
	DefaultJobRepo string `json:"default_job_repo"`
	// DefaultJobBranch is the branch the Add job form starts with; empty for the form's own default.
	DefaultJobBranch string `json:"default_job_branch"`
}

// DefaultGeneralSettings are in force until an administrator stores others.
func DefaultGeneralSettings() GeneralSettings {
	return GeneralSettings{WeekStart: WeekStartSunday, DefaultTimezone: "UTC"}
}

// LoadGeneralSettings returns the stored settings, or the defaults when none
// are stored. A stored document missing a field reads as that field's default.
func LoadGeneralSettings(ctx context.Context, db DBTX) (GeneralSettings, error) {
	var raw []byte
	err := db.QueryRow(ctx, "SELECT value FROM instance_settings WHERE key = $1", generalSettingsKey).Scan(&raw)
	s := DefaultGeneralSettings()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return s, nil
	case err != nil:
		return GeneralSettings{}, fmt.Errorf("load general settings: %w", err)
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return GeneralSettings{}, fmt.Errorf("load general settings: decode: %w", err)
	}
	return s, nil
}

// SaveGeneralSettings stores or replaces the settings. Pass a transaction to
// write an audit entry atomically with the change. It does not validate.
func SaveGeneralSettings(ctx context.Context, db DBTX, s GeneralSettings) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("save general settings: %w", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO instance_settings (key, value) VALUES ($1, $2)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, generalSettingsKey, raw); err != nil {
		return fmt.Errorf("save general settings: %w", err)
	}
	return nil
}
