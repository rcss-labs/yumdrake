package notify

import (
	"context"
	"errors"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// KindStepApprovalPrefix starts the kind of a message about a mid-run
// approval: "step_approval:<approval id>:<event>", so each request has its
// own messages (a run has at most one notification per kind).
const KindStepApprovalPrefix = "step_approval:"

// Events of a mid-run approval message.
const (
	StepApprovalRequested = "requested"
	StepApprovalApproved  = "approved"
	StepApprovalRejected  = "rejected"
	StepApprovalExpired   = "expired"
)

// StepApprovalNotice is what a mid-run approval message says.
type StepApprovalNotice struct {
	Approval store.StepApproval
	// Event is one of the StepApproval* events.
	Event string
	// Job, Environment and RequestedBy (a display name) describe the run.
	Job, Environment, RequestedBy string
	// By is who decided, for approved and rejected; "" otherwise.
	By string
	// Channel is where the message goes: the job's approval.slack or
	// notify.slack, as for job approvals. "" or spec.ApprovalSlackNone sends nothing.
	Channel   string
	PublicURL string
}

// errStepApprovalTODO marks the contract stub; the notify task replaces it.
var errStepApprovalTODO = errors.New("step approval messages are not built yet")

// EnqueueStepApproval queues the Slack message of a mid-run approval event, in
// the caller's transaction. Queuing the same event twice does nothing.
func EnqueueStepApproval(ctx context.Context, tx store.DBTX, n StepApprovalNotice, now time.Time) error {
	return errStepApprovalTODO
}
