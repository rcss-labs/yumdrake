package engine

import (
	"context"
	"errors"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// ErrStepApprovalClosed means the mid-run approval was decided, expired or
// cancelled before this decision: nothing was recorded.
var ErrStepApprovalClosed = errors.New("the approval is closed")

// StepApprovalVoteView is one person's decision on a mid-run approval.
type StepApprovalVoteView struct {
	Person   store.StepApprovalPerson `json:"person"`
	Decision string                   `json:"decision"` // approved | rejected
	Comment  string                   `json:"comment"`
	At       time.Time                `json:"at"`
}

// StepApprovalView is a mid-run approval as the API, the web and the CLI show
// it, seen by one principal.
type StepApprovalView struct {
	ID          int64      `json:"id"`
	RunID       int64      `json:"run_id"`
	Job         string     `json:"job"`
	Environment string     `json:"environment"`
	Step        string     `json:"step"`
	Key         string     `json:"key"`
	Title       string     `json:"title"`
	Summary     string     `json:"summary"`
	Link        string     `json:"link"`
	Groups      []string   `json:"groups"`
	Users       []string   `json:"users"`
	Required    int        `json:"required"`
	RequestedBy string     `json:"requested_by"`
	RequestedAt time.Time  `json:"requested_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	State       string     `json:"state"`
	DecidedAt   *time.Time `json:"decided_at"`
	// DecidedBy is who approved or who rejected; empty otherwise.
	DecidedBy []store.StepApprovalPerson `json:"decided_by"`
	Comment   string                     `json:"comment"`
	Votes     []StepApprovalVoteView     `json:"votes"`
	// MayDecide says the principal may approve or reject it now; Reason says
	// why not when false (for an open request).
	MayDecide bool   `json:"may_decide"`
	Reason    string `json:"reason"`
}

// errStepApprovalTODO marks the contract stubs; the engine task replaces them.
var errStepApprovalTODO = errors.New("mid-run approvals are not built yet")

// DecideStepApproval records p's approval (approve true) or rejection of the
// mid-run approval id. p needs the approve grant on the run's target, must be
// named by the request's groups or users, must not have started the run
// (administrators included), and decides once. Errors: ErrForbidden (wrapped,
// with the reason), ErrStepApprovalClosed, store.ErrNotFound. When the last
// required approval arrives or someone rejects, the request ends and the run
// is advanced.
func (e *Engine) DecideStepApproval(ctx context.Context, p auth.Principal, id int64, approve bool, comment string) error {
	return errStepApprovalTODO
}

// StepApprovalsOfRun lists every mid-run approval of the run, oldest first,
// as p sees it. The caller has checked p may view the run.
func (e *Engine) StepApprovalsOfRun(ctx context.Context, p auth.Principal, runID int64) ([]StepApprovalView, error) {
	return nil, errStepApprovalTODO
}

// OpenStepApprovals lists the open mid-run approvals of runs p may view,
// soonest to expire first.
func (e *Engine) OpenStepApprovals(ctx context.Context, p auth.Principal) ([]StepApprovalView, error) {
	return nil, errStepApprovalTODO
}
