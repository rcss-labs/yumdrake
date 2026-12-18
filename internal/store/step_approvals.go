package store

import "time"

// States of a step approval (step_approvals.state).
const (
	StepApprovalOpen      = "open"
	StepApprovalApproved  = "approved"
	StepApprovalRejected  = "rejected"
	StepApprovalExpired   = "expired"
	StepApprovalCancelled = "cancelled"
)

// StepApproval is one approval asked for in the middle of a run, by an approval
// step or by a step that pauses through internal/approval. (LegID, Key) is
// unique: a later attempt of the leg finds the request an earlier one opened.
type StepApproval struct {
	ID, RunID, LegID int64
	Key, StepName    string
	Title, Summary   string
	Link             string
	// ApproverGroups and ApproverUsers are who may approve (spec.Approvers).
	ApproverGroups, ApproverUsers []string
	Required                      int
	// RequestedBy started the run and never counts as an approver.
	RequestedBy            int64
	RequestedAt, ExpiresAt time.Time
	State                  string // one of the StepApproval* states
	DecidedAt              *time.Time
	// DecidedBy is who approved (in order) or who rejected; empty otherwise.
	DecidedBy []StepApprovalPerson
	// Comment is the rejecter's or last approver's comment, or why it was cancelled.
	Comment     string
	AnnouncedAt *time.Time
}

// StepApprovalPerson is someone who decided, as stored on the request.
type StepApprovalPerson struct {
	UserID int64  `json:"user_id"`
	Email  string `json:"email"`
	Name   string `json:"name"`
}

// StepApprovalVote is one person's decision on a step approval.
type StepApprovalVote struct {
	ApprovalID, UserID int64
	Decision           string // approved | rejected
	Comment            string
	At                 time.Time
}
