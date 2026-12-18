package ecrpromote

import (
	"context"
	"time"
)

// Approver asks people for an approval in the middle of a leg and waits for
// the answer.
//
// TEMPORARY: it mirrors approval.Waiter of the approval engine (PR #179) with
// local types until that contract is on main; then this file goes and Deps
// takes an approval.Waiter. A nil Approver means approvals are not available,
// and a gate that needs one fails the leg saying so.
type Approver interface {
	// Open asks for the approval, once per (leg, Key): a later attempt that
	// opens the same Key re-attaches to the same request.
	Open(ctx context.Context, leg ApprovalLeg, request ApprovalRequest) (ApprovalPending, error)
	// Wait blocks until the request is decided; when ctx ends it returns
	// ctx.Err() and leaves the request open.
	Wait(ctx context.Context, pending ApprovalPending) (ApprovalDecision, error)
	// Withdraw ends an open request as cancelled.
	Withdraw(ctx context.Context, pending ApprovalPending, reason string) error
}

// ApprovalLeg names the leg that asks.
type ApprovalLeg struct{ RunID, LegID int64 }

// ApprovalRequest is what the people asked read and who may answer.
type ApprovalRequest struct {
	// Key names the request within the leg, for example "scan:<digest>".
	Key      string
	Groups   []string
	Users    []string
	Required int           // distinct approvers needed; 0 means 1
	Expires  time.Duration // 0 means the engine's default (24h)
	Title    string
	Summary  string
}

// ApprovalPending is an open request.
type ApprovalPending struct {
	ID        int64
	Key       string
	ExpiresAt time.Time
}

// ApprovalDecision is the answer. Outcome is one of the Approval* values.
type ApprovalDecision struct {
	Outcome string
	By      []string // who decided, by name or email
	Comment string
	At      time.Time
}

// Approval outcomes: approved carries on, rejected and expired fail the leg,
// cancelled cancels it.
const (
	ApprovalApproved  = "approved"
	ApprovalRejected  = "rejected"
	ApprovalExpired   = "expired"
	ApprovalCancelled = "cancelled"
)
