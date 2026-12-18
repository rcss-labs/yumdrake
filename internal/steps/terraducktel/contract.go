// Package terraducktel holds the executors of the terraducktel-apply,
// terraducktel-plan and terraducktel-drift steps.
package terraducktel

import (
	"context"
	"time"

	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
)

// Approval states.
const (
	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"
	ApprovalExpired  = "expired"
	// ApprovalWithdrawn: the leg withdrew the request (approved in
	// TerraDuckTel, cancelled, or the plan turned out to change nothing).
	ApprovalWithdrawn = "withdrawn"
)

// ApprovalRequest asks for a Yumdrake approval between the plan and the apply.
// Key is the same on every attempt of the leg, so a restarted leg finds its
// request again instead of opening a second one.
//
// TODO(approvals): this is a local seam until the approval engine's contract
// is on main; then an adapter maps it onto the engine.
type ApprovalRequest struct {
	Key     string
	RunID   int64
	LegID   int64
	Step    string
	Service string
	Groups  []string
	Users   []string
	Expires time.Duration
	// Summary is what the approver reads: counts, addresses and the link.
	Summary string
}

// ApprovalStatus is where a request stands. By names the person who decided
// (empty while pending); the run's starter never counts as an approver.
type ApprovalStatus struct {
	State   string
	By      string
	At      time.Time
	Comment string
}

// Approvals is what the apply leg needs of the approval engine. The leg polls
// Status on the same tick as it polls TerraDuckTel.
type Approvals interface {
	Request(ctx context.Context, req ApprovalRequest) (id string, err error)
	Status(ctx context.Context, id string) (ApprovalStatus, error)
	Withdraw(ctx context.Context, id, reason string) error
}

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
	Approvals Approvals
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
