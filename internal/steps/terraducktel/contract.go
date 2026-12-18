// Package terraducktel holds the executors of the terraducktel-apply,
// terraducktel-plan and terraducktel-drift steps.
package terraducktel

import (
	"context"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
)

// Clock lets tests run the waits without real time.
type Clock interface {
	Now() time.Time
	// Sleep waits d or until ctx ends, and returns ctx's error in that case.
	Sleep(ctx context.Context, d time.Duration) error
}

// Deps are what the executors need from the outside.
type Deps struct {
	// Client returns the API client of the named connection, built from the
	// stored row and its decrypted key. Its errors carry no credential.
	Client    func(ctx context.Context, connection string) (tdt.API, error)
	Approvals approval.Waiter
	// Secrets reads secret variables by their pinned ARN (the runner's own
	// identity); *secretsmanager.Client satisfies it.
	Secrets   SecretsAPI
	PollEvery time.Duration // default 15s
	Clock     Clock         // nil means real time
}

// Change is one resource the plan changes.
type Change struct {
	Address string `json:"address"`
	Action  string `json:"action"` // create | update | delete | replace
}

// Check is the outcome of one of TerraDuckTel's gates (OPA policy, Checkov,
// cost) as its run timeline reports it.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	// Detail is the first line of the step's output, at most 200 characters.
	Detail string `json:"detail,omitempty"`
}

// Result is the leg's result for terraducktel-apply and terraducktel-plan.
type Result struct {
	Connection  string   `json:"connection"`
	WorkspaceID string   `json:"workspace_id"`
	Workspace   string   `json:"workspace"`
	RunID       string   `json:"run_id,omitempty"`
	RunURL      string   `json:"run_url,omitempty"`
	Status      string   `json:"status,omitempty"` // TerraDuckTel's last run status
	Add         int      `json:"add"`
	Change      int      `json:"change"`
	Destroy     int      `json:"destroy"`
	Changes     []Change `json:"changes,omitempty"` // at most 200
	Checks      []Check  `json:"checks,omitempty"`
	// ApprovedBy is the Yumdrake approver; ApprovedOutside the TerraDuckTel
	// user that approved there instead (see the apply step).
	ApprovedBy      string `json:"approved_by,omitempty"`
	ApprovedOutside string `json:"approved_outside,omitempty"`
	// NotUndone is always true for apply: a restore never reverts Terraform.
	NotUndone bool `json:"not_undone,omitempty"`
}

// DriftResult is the leg's result for terraducktel-drift.
type DriftResult struct {
	Connection  string     `json:"connection"`
	WorkspaceID string     `json:"workspace_id"`
	Workspace   string     `json:"workspace"`
	HasDrift    bool       `json:"has_drift"`
	DetectedAt  *time.Time `json:"detected_at,omitempty"`
	Modified    int        `json:"modified"`
	Untracked   int        `json:"untracked"`
	Deleted     int        `json:"deleted"`
	Mismatch    int        `json:"mismatch"`
	Resources   []string   `json:"resources,omitempty"` // addresses, at most 200
}
