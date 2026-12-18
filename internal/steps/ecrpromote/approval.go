package ecrpromote

import (
	"context"
	"time"
)

// Approver asks people for an approval in the middle of a leg and waits for
// the answer.
//
// TEMPORARY: it stands in for the approval engine's wait-for-approval seam
// until that contract is on main; then the engine is wired in behind it (or
// replaces it) and runnerapp passes it. A nil Approver means approvals are not
// available, and a gate that needs one fails the leg saying so.
type Approver interface {
	// Await asks for the approval the request describes, once per Key (a
	// second call with the same Key, on this or a later attempt, waits for the
	// same request), and blocks until it is decided, it expires or ctx ends.
	Await(ctx context.Context, request ApprovalRequest) (ApprovalDecision, error)
}

// ApprovalRequest is what the people asked read and who may answer.
type ApprovalRequest struct {
	RunID int64
	LegID int64
	// Key names the request within the leg, for example "scan:<digest>".
	Key      string
	Groups   []string
	Users    []string
	Required int // distinct approvers needed; 0 means 1
	// Expires is how long the request stays open; 0 means the engine's default.
	Expires time.Duration
	// Summary is one line for people, such as "3 high findings in apps/api@sha256:…".
	Summary string
}

// ApprovalDecision is the answer.
type ApprovalDecision struct {
	// State is "approved", "rejected" or "expired".
	State string
	// By are the people who decided (approvers, or the one who rejected).
	By      []string
	Comment string
}

// Approval decision states.
const (
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"
	ApprovalExpired  = "expired"
)
