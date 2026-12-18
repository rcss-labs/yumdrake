package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Plan file retention values of TerragruntSettings.PlanRetention.
const (
	// RetentionRun deletes the plan files with the run's workspace, at the end of the run.
	RetentionRun = "run"
	// RetentionLeg deletes them as soon as the step's leg ends.
	RetentionLeg = "leg"
)

// TerragruntSettings are Admin, Terragrunt: what a terragrunt-plan or
// terragrunt-apply step may use. They hold no credentials: a task runs with
// the task role of its run location. They live in the terragrunt_settings
// table (one row), which the runner may read, because the plan is made there.
type TerragruntSettings struct {
	// Image is the default image (Terragrunt plus Terraform or OpenTofu),
	// pinned by digest: repository@sha256:<64 hex>. "" means Terragrunt is not
	// configured and every terragrunt step fails its plan.
	Image string `json:"image"`
	// OtherImages are further images a step may name with image:, each pinned by digest.
	OtherImages []string `json:"other_images"`
	// RunLocations are the run location names (accounts.yaml) a step may use
	// with run_in. Their task role is Terraform's AWS identity.
	RunLocations []string `json:"run_locations"`
	// Default timeouts, in seconds.
	PlanTimeoutSeconds     int `json:"plan_timeout_seconds"`
	ApprovalTimeoutSeconds int `json:"approval_timeout_seconds"`
	ApplyTimeoutSeconds    int `json:"apply_timeout_seconds"`
	// MaxParallelism is passed as --parallelism to `terragrunt run --all`.
	MaxParallelism int `json:"max_parallelism"`
	// PlanRetention is RetentionRun or RetentionLeg.
	PlanRetention string `json:"plan_retention"`
	// UpdatedAt and UpdatedBy (a user's display name) are set by Save; zero when never saved.
	UpdatedAt time.Time `json:"updated_at,omitzero"`
	UpdatedBy string    `json:"updated_by,omitempty"`
}

// DefaultTerragruntSettings are in force until an administrator stores others.
func DefaultTerragruntSettings() TerragruntSettings {
	return TerragruntSettings{
		OtherImages: []string{}, RunLocations: []string{},
		PlanTimeoutSeconds: 30 * 60, ApprovalTimeoutSeconds: 24 * 60 * 60, ApplyTimeoutSeconds: 60 * 60,
		MaxParallelism: 4, PlanRetention: RetentionRun,
	}
}

// PlanTimeout, ApprovalTimeout and ApplyTimeout are the timeouts as durations.
func (s TerragruntSettings) PlanTimeout() time.Duration {
	return time.Duration(s.PlanTimeoutSeconds) * time.Second
}

func (s TerragruntSettings) ApprovalTimeout() time.Duration {
	return time.Duration(s.ApprovalTimeoutSeconds) * time.Second
}

func (s TerragruntSettings) ApplyTimeout() time.Duration {
	return time.Duration(s.ApplyTimeoutSeconds) * time.Second
}

// AllowsImage says whether a step may use image: the default or one of the others.
func (s TerragruntSettings) AllowsImage(image string) bool {
	if image == "" {
		return false
	}
	if image == s.Image {
		return true
	}
	for _, other := range s.OtherImages {
		if other == image {
			return true
		}
	}
	return false
}

// AllowsRunLocation says whether a step may use run_in name.
func (s TerragruntSettings) AllowsRunLocation(name string) bool {
	for _, location := range s.RunLocations {
		if location == name {
			return true
		}
	}
	return false
}

// LoadTerragruntSettings returns the stored settings, or the defaults when none
// are stored. Nil lists read as empty ones, so the API answers [] and never null.
func LoadTerragruntSettings(ctx context.Context, db DBTX) (TerragruntSettings, error) {
	var s TerragruntSettings
	err := db.QueryRow(ctx, `SELECT image, other_images, run_locations, plan_timeout_seconds,
approval_timeout_seconds, apply_timeout_seconds, max_parallelism, plan_retention, updated_at, updated_by
FROM terragrunt_settings WHERE id = 1`).Scan(&s.Image, &s.OtherImages, &s.RunLocations,
		&s.PlanTimeoutSeconds, &s.ApprovalTimeoutSeconds, &s.ApplyTimeoutSeconds,
		&s.MaxParallelism, &s.PlanRetention, &s.UpdatedAt, &s.UpdatedBy)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return DefaultTerragruntSettings(), nil
	case err != nil:
		return TerragruntSettings{}, fmt.Errorf("load terragrunt settings: %w", err)
	}
	if s.OtherImages == nil {
		s.OtherImages = []string{}
	}
	if s.RunLocations == nil {
		s.RunLocations = []string{}
	}
	return s, nil
}

// SaveTerragruntSettings stores or replaces the one settings row, recording by
// as the user who changed it. Pass a transaction to write an audit entry
// atomically with the change. It does not validate.
func SaveTerragruntSettings(ctx context.Context, db DBTX, s TerragruntSettings, by string) error {
	otherImages, runLocations := s.OtherImages, s.RunLocations
	if otherImages == nil {
		otherImages = []string{}
	}
	if runLocations == nil {
		runLocations = []string{}
	}
	if _, err := db.Exec(ctx, `INSERT INTO terragrunt_settings (id, image, other_images, run_locations,
plan_timeout_seconds, approval_timeout_seconds, apply_timeout_seconds, max_parallelism, plan_retention,
updated_at, updated_by)
VALUES (1, $1, $2, $3, $4, $5, $6, $7, $8, now(), $9)
ON CONFLICT (id) DO UPDATE SET image = EXCLUDED.image, other_images = EXCLUDED.other_images,
run_locations = EXCLUDED.run_locations, plan_timeout_seconds = EXCLUDED.plan_timeout_seconds,
approval_timeout_seconds = EXCLUDED.approval_timeout_seconds, apply_timeout_seconds = EXCLUDED.apply_timeout_seconds,
max_parallelism = EXCLUDED.max_parallelism, plan_retention = EXCLUDED.plan_retention,
updated_at = now(), updated_by = EXCLUDED.updated_by`,
		s.Image, otherImages, runLocations, s.PlanTimeoutSeconds, s.ApprovalTimeoutSeconds, s.ApplyTimeoutSeconds,
		s.MaxParallelism, s.PlanRetention, by); err != nil {
		return fmt.Errorf("save terragrunt settings: %w", err)
	}
	return nil
}
