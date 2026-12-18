package terragrunt

import (
	"context"
	"time"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
)

// Decision states.
const (
	DecisionApproved  = "approved"
	DecisionRejected  = "rejected"
	DecisionExpired   = "expired"
	DecisionCancelled = "cancelled"
)

// ApprovalRequest asks the approval engine for a go-ahead between the plan
// and the apply of one leg.
type ApprovalRequest struct {
	// Step is the step's name.
	Step string
	// Groups, Users and Required are the step's approve: field. The approver
	// also needs the approve grant of the environment, and the person who
	// started the run never counts.
	Groups, Users []string
	Required      int
	// Expires is how long the request stays open; then the decision is expired.
	Expires time.Duration
	// Summary is what the approvers are shown.
	Summary Summary
}

// Decision is how an approval request ended.
type Decision struct {
	// State is DecisionApproved, DecisionRejected, DecisionExpired or DecisionCancelled.
	State string
	// By are the people who decided (display names), in the order they did.
	By []string
	// Note is the rejecter's reason, if any.
	Note string
}

// Approvals is the seam to the approval engine. Until the engine's contract
// is on main it is a local interface; the runner wires an adapter to it.
type Approvals interface {
	// Await opens the request for the leg (or finds the one an earlier
	// attempt of the leg opened: it never asks twice) and returns when it is
	// decided, has expired, or a person cancelled the leg. An error means the
	// state of the request could not be read; the caller ends the leg unknown.
	Await(ctx context.Context, env runner.Env, claimed queue.Claimed, req ApprovalRequest) (Decision, error)
}
