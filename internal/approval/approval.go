// Package approval is the seam a step calls to pause a leg for people's
// approval and learn their decision: terraducktel-apply and terragrunt-apply
// between their plan and their apply, ecr-promote when a scan asks for it.
//
// A step builds a Request (who may approve, how many, for how long, and what
// they are shown), calls Waiter.Open with its leg, then Waiter.Wait. Open is
// idempotent per leg and Key: a later attempt of the same leg (after a runner
// restart or a lost lease) finds the request the earlier attempt opened, and
// a decision already made is returned at once. Approvers decide from the run
// page, the approvals queue, the API or Slack; the step only waits.
//
// The rules every request follows, whoever implements Waiter:
//   - From only narrows who may approve: an approver also needs the approve
//     grant for the run's environment.
//   - The person who started the run never counts, administrators included.
//   - Required distinct people must approve; one rejection ends the request.
//   - A request not decided within Expires ends as Expired.
//   - Cancelling the run ends it as Cancelled, and so does Withdraw.
//
// Map the outcome to the leg: Approved carries on, Rejected and Expired fail
// the leg, Cancelled ends it cancelled. Context errors from Wait mean the
// attempt is ending (lease lost, shutdown): return without deciding anything,
// and the next attempt re-attaches with Open.
package approval

import (
	"context"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Outcome is how a request ended.
type Outcome string

const (
	// Approved: Required distinct people approved.
	Approved Outcome = "approved"
	// Rejected: someone allowed to approve rejected.
	Rejected Outcome = "rejected"
	// Expired: nobody decided within Expires.
	Expired Outcome = "expired"
	// Cancelled: the run or leg was cancelled, or the step withdrew the request.
	Cancelled Outcome = "cancelled"
)

// Leg is the leg a request belongs to.
type Leg struct {
	RunID, LegID int64
}

// Request is what a step asks.
type Request struct {
	// Key names the request within the leg and must be the same on every
	// attempt, for example "apply". A leg may open several requests with
	// different keys, one after the other.
	Key string
	// From is who may approve (the step's approve or from field).
	From spec.Approvers
	// Required is how many distinct people must approve; 0 means 1, at most
	// spec.MaxApprovalRequired.
	Required int
	// Expires is how long the request waits; 0 means spec.DefaultApprovalExpires,
	// at most spec.MaxApprovalExpires.
	Expires time.Duration
	// Title is one line saying what is approved, for example
	// "Apply 3 to add, 1 to change, 0 to destroy in workspace prod-network".
	Title string
	// Summary is plain text, several lines allowed, shown on the run page and
	// in the Slack message under the title. Never put secrets in it.
	Summary string
	// Link is an optional https URL with more detail (a TerraDuckTel run).
	Link string
}

// Pending is an open (or already decided) request, as Open returns it.
type Pending struct {
	ID        int64
	Key       string
	ExpiresAt time.Time
}

// Person is someone who decided.
type Person struct {
	UserID int64
	Email  string
	Name   string
}

// Display is the person's name, or their email when they have none.
func (p Person) Display() string {
	if p.Name != "" {
		return p.Name
	}
	return p.Email
}

// Decision is how a request ended and who decided it.
type Decision struct {
	Outcome Outcome
	// By lists who decided: for Approved the people who approved, in order;
	// for Rejected the person who rejected; empty for Expired and Cancelled.
	By []Person
	// Comment is the rejecter's comment, or the last approver's.
	Comment string
	// At is when the request ended.
	At time.Time
}

// DecidedBy names the deciders for a comment or a log line: "Alice, Bob".
func (d Decision) DecidedBy() string {
	names := make([]string, 0, len(d.By))
	for _, p := range d.By {
		names = append(names, p.Display())
	}
	return strings.Join(names, ", ")
}

// Waiter opens requests and waits for their decision. The runner gives each
// executor that needs one a Waiter through its Deps.
type Waiter interface {
	// Open opens the request for the leg, or returns the one an earlier
	// attempt of the leg opened with the same Key (whatever its state).
	Open(ctx context.Context, leg Leg, req Request) (Pending, error)
	// Wait blocks until the request ends and returns its decision. It returns
	// ctx's error when ctx ends first; the request stays open.
	Wait(ctx context.Context, p Pending) (Decision, error)
	// Withdraw ends an open request as Cancelled, for example when the change
	// was approved outside Yumdrake or there turned out to be nothing to
	// approve. reason is shown on the run page. Withdrawing a request that
	// has ended already does nothing.
	Withdraw(ctx context.Context, p Pending, reason string) error
}
