// Package terraducktel holds the executors of the terraducktel-apply,
// terraducktel-plan and terraducktel-drift steps.
package terraducktel

import (
	"context"
	"strings"
	"time"

	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
)

// The approval seam below mirrors package internal/approval (approvals PR
// #179: Leg, Request, Pending, Outcome, Person, Decision, Waiter) one to one,
// so that wiring it in is a type swap.
//
// TODO(approvals): once internal/approval is on main, replace these types
// with approval.Leg, approval.Request, approval.Pending, approval.Decision
// and approval.Waiter (From becomes spec.Approvers), and delete them here.

// ApprovalLeg names the leg that waits.
type ApprovalLeg struct {
	RunID, LegID int64
}

// ApprovalRequest asks for a Yumdrake approval between the plan and the apply.
// Key is the same on every attempt of the leg, so a restarted leg re-attaches
// to its request instead of opening a second one. Required 0 means 1;
// Expires 0 means 24h. Summary is what the approver reads (counts, addresses),
// Link the TerraDuckTel run.
type ApprovalRequest struct {
	Key      string
	Groups   []string
	Users    []string
	Required int
	Expires  time.Duration
	Title    string
	Summary  string
	Link     string
}

// ApprovalPending is an open request.
type ApprovalPending struct {
	ID        int64
	Key       string
	ExpiresAt time.Time
}

// ApprovalOutcome is how a request ended.
type ApprovalOutcome string

// Outcomes. Approved: carry on. Rejected or Expired: fail the leg. Cancelled
// (also what Withdraw ends a request as): the leg is cancelled, unless the leg
// itself withdrew it (approved in TerraDuckTel, or nothing to apply).
const (
	ApprovalApproved  ApprovalOutcome = "approved"
	ApprovalRejected  ApprovalOutcome = "rejected"
	ApprovalExpired   ApprovalOutcome = "expired"
	ApprovalCancelled ApprovalOutcome = "cancelled"
)

// ApprovalPerson is one person who decided.
type ApprovalPerson struct {
	UserID      int64
	Email, Name string
}

// ApprovalDecision is the end of a request. The run's starter never counts as
// an approver.
type ApprovalDecision struct {
	Outcome ApprovalOutcome
	By      []ApprovalPerson
	Comment string
	At      time.Time
}

// DecidedBy names who decided, for logs and the approve comment.
func (d ApprovalDecision) DecidedBy() string {
	names := make([]string, 0, len(d.By))
	for _, p := range d.By {
		switch {
		case p.Name != "":
			names = append(names, p.Name)
		case p.Email != "":
			names = append(names, p.Email)
		}
	}
	return strings.Join(names, ", ")
}

// Approvals is what the apply leg needs of the approval engine.
//   - Open is idempotent per (leg, Key): a later attempt re-attaches.
//   - Wait blocks until the request is decided; when ctx ends it returns
//     ctx.Err() and leaves the request open.
//   - Withdraw ends an open request as Cancelled (and unblocks a Wait).
//
// The leg runs Wait in a goroutine and keeps polling TerraDuckTel meanwhile,
// so a run approved in TerraDuckTel is seen at once and the request withdrawn.
// A waiting leg holds its runner slot and heartbeats.
type Approvals interface {
	Open(ctx context.Context, leg ApprovalLeg, req ApprovalRequest) (ApprovalPending, error)
	Wait(ctx context.Context, p ApprovalPending) (ApprovalDecision, error)
	Withdraw(ctx context.Context, p ApprovalPending, reason string) error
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
