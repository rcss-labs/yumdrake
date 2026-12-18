package terragrunt

import (
	"context"
	"strings"
	"time"
)

// This file mirrors the approval engine's seam (package internal/approval,
// PR #179: Waiter, Leg, Request, Pending, Decision, Person, Outcome) until
// that contract is on main. Then these declarations become type aliases of
// the approval package's and the executor's code does not change.

// Outcome is how a request ended.
type Outcome string

// The outcomes, as the approval package names them.
const (
	Approved  Outcome = "approved"
	Rejected  Outcome = "rejected"
	Expired   Outcome = "expired"
	Cancelled Outcome = "cancelled"
)

// Approvers mirrors spec.Approvers: the step's approve: field.
type Approvers struct {
	Groups, Users []string
	Line          int
}

// Leg is the leg a request belongs to.
type Leg struct {
	RunID, LegID int64
}

// Request is what the step asks: Key is the same on every attempt of the leg
// ("apply"); From who may approve; Required how many distinct people (0 means
// 1); Expires how long it waits (0 means the engine's default); Title one line
// and Summary plain text shown to the approvers, never a secret; Link an
// optional https URL.
type Request struct {
	Key      string
	From     Approvers
	Required int
	Expires  time.Duration
	Title    string
	Summary  string
	Link     string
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
	By      []Person
	Comment string
	At      time.Time
}

// DecidedBy names the deciders: "Alice, Bob".
func (d Decision) DecidedBy() string {
	names := make([]string, 0, len(d.By))
	for _, p := range d.By {
		names = append(names, p.Display())
	}
	return strings.Join(names, ", ")
}

// Waiter opens approval requests and waits for their decision.
//
// Map the outcome to the leg: Approved carries on, Rejected and Expired fail
// the leg, Cancelled ends it cancelled. A context error from Wait means the
// attempt is ending: return without deciding; the next attempt re-attaches
// with Open (idempotent per leg and Key).
type Waiter interface {
	Open(ctx context.Context, leg Leg, req Request) (Pending, error)
	Wait(ctx context.Context, p Pending) (Decision, error)
	// Withdraw ends an open request as Cancelled (reason shown on the run page).
	Withdraw(ctx context.Context, p Pending, reason string) error
}
