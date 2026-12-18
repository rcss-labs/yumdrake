package terragrunt

import (
	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// The approval engine's seam, under the names this package uses. The leg asks
// with Waiter.Open (idempotent per leg and Key) and Waiter.Wait; Approved
// carries on, Rejected and Expired fail the leg, Cancelled ends it cancelled,
// and a context error from Wait returns without deciding.
type (
	Waiter    = approval.Waiter
	Leg       = approval.Leg
	Request   = approval.Request
	Pending   = approval.Pending
	Decision  = approval.Decision
	Person    = approval.Person
	Outcome   = approval.Outcome
	Approvers = spec.Approvers
)

// The outcomes.
const (
	Approved  = approval.Approved
	Rejected  = approval.Rejected
	Expired   = approval.Expired
	Cancelled = approval.Cancelled
)
