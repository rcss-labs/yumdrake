package approval

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// DefaultPoll is how often DBWaiter looks at an open request.
const DefaultPoll = 5 * time.Second

// withdrawnByCancel is the reason of a request ended because its leg was cancelled.
const withdrawnByCancel = "the leg was cancelled"

// DBWaiter is the runner's Waiter: it keeps requests in step_approvals and
// polls them. The runner's database role may only read runs, run steps and
// legs, and read, insert and update step_approvals, so this type touches
// nothing else: people's decisions, the Slack messages and the audit belong to
// the orchestrator, which announces a request the runner opened on its next
// sweep (announced_at is still empty then).
type DBWaiter struct {
	DB store.DBTX
	// Poll is the time between two looks at an open request; zero means DefaultPoll.
	Poll time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// NewDBWaiter returns a Waiter over db with the default poll interval.
func NewDBWaiter(db store.DBTX) *DBWaiter { return &DBWaiter{DB: db} }

var _ Waiter = (*DBWaiter)(nil)

func (w *DBWaiter) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *DBWaiter) poll() time.Duration {
	if w.Poll > 0 {
		return w.Poll
	}
	return DefaultPoll
}

// Open opens the request for the leg or returns the one an earlier attempt
// opened under the same Key. The first attempt decides the words, who may
// approve and the expiry; a later one gets that request back as it stands.
func (w *DBWaiter) Open(ctx context.Context, leg Leg, req Request) (Pending, error) {
	switch {
	case req.Key == "":
		return Pending{}, errors.New("approval request has no key")
	case req.From.Empty():
		return Pending{}, errors.New("approval request names nobody who may approve")
	case req.Required < 0 || req.Required > spec.MaxApprovalRequired:
		return Pending{}, fmt.Errorf("approval request needs %d approvers: between 1 and %d are allowed", req.Required, spec.MaxApprovalRequired)
	case req.Expires < 0 || req.Expires > spec.MaxApprovalExpires:
		return Pending{}, fmt.Errorf("approval request waits %s: at most %s is allowed", req.Expires, spec.MaxApprovalExpires)
	}
	required, expires := req.Required, req.Expires
	if required == 0 {
		required = 1
	}
	if expires == 0 {
		expires = spec.DefaultApprovalExpires
	}
	run, err := store.GetRun(ctx, w.DB, leg.RunID)
	if err != nil {
		return Pending{}, fmt.Errorf("approval request: %w", err)
	}
	l, err := store.GetLeg(ctx, w.DB, leg.LegID)
	if err != nil {
		return Pending{}, fmt.Errorf("approval request: %w", err)
	}
	if l.RunID != run.ID {
		return Pending{}, fmt.Errorf("approval request: leg %d does not belong to run %d", l.ID, run.ID)
	}
	stepName := ""
	if l.StepID != nil {
		steps, err := store.StepsOfRun(ctx, w.DB, run.ID)
		if err != nil {
			return Pending{}, fmt.Errorf("approval request: %w", err)
		}
		for _, s := range steps {
			if s.ID == *l.StepID {
				stepName = s.Name
			}
		}
	}
	now := w.now()
	row, err := store.OpenStepApproval(ctx, w.DB, store.StepApproval{
		RunID: run.ID, LegID: l.ID, Key: req.Key, StepName: stepName, Title: req.Title, Summary: req.Summary, Link: req.Link,
		ApproverGroups: req.From.Groups, ApproverUsers: req.From.Users, Required: required,
		RequestedBy: run.RequestedBy, RequestedAt: now, ExpiresAt: now.Add(expires),
	})
	if err != nil {
		return Pending{}, fmt.Errorf("approval request: %w", err)
	}
	return Pending{ID: row.ID, Key: row.Key, ExpiresAt: row.ExpiresAt}, nil
}

// Wait polls the request until it has ended and returns how. A cancel request
// on the leg withdraws the request first and returns Cancelled. It returns
// ctx's error when ctx ends first, and leaves the request open.
func (w *DBWaiter) Wait(ctx context.Context, p Pending) (Decision, error) {
	ticker := time.NewTicker(w.poll())
	defer ticker.Stop()
	for {
		row, err := store.GetStepApproval(ctx, w.DB, p.ID)
		if err != nil {
			if ctx.Err() != nil {
				return Decision{}, ctx.Err()
			}
			return Decision{}, fmt.Errorf("waiting for approval %d: %w", p.ID, err)
		}
		if row.State == store.StepApprovalOpen {
			leg, err := store.GetLeg(ctx, w.DB, row.LegID)
			if err != nil {
				if ctx.Err() != nil {
					return Decision{}, ctx.Err()
				}
				return Decision{}, fmt.Errorf("waiting for approval %d: %w", p.ID, err)
			}
			if leg.CancelRequested {
				if err := w.Withdraw(ctx, p, withdrawnByCancel); err != nil {
					return Decision{}, err
				}
				continue // read what it ended as: a decision may have won the race
			}
		} else {
			return decisionOf(row), nil
		}
		select {
		case <-ctx.Done():
			return Decision{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

// Withdraw ends the request as cancelled with reason when it is still open.
func (w *DBWaiter) Withdraw(ctx context.Context, p Pending, reason string) error {
	err := store.CloseStepApproval(ctx, w.DB, p.ID, store.StepApprovalCancelled, nil, reason, w.now())
	if err != nil && !errors.Is(err, store.ErrAlreadyDecided) {
		return fmt.Errorf("withdraw approval %d: %w", p.ID, err)
	}
	return nil
}

// decisionOf maps an ended request to its Decision.
func decisionOf(row store.StepApproval) Decision {
	d := Decision{Comment: row.Comment}
	switch row.State {
	case store.StepApprovalApproved:
		d.Outcome = Approved
	case store.StepApprovalRejected:
		d.Outcome = Rejected
	case store.StepApprovalExpired:
		d.Outcome = Expired
	default:
		d.Outcome = Cancelled
	}
	if d.Outcome == Approved || d.Outcome == Rejected {
		for _, p := range row.DecidedBy {
			d.By = append(d.By, Person{UserID: p.UserID, Email: p.Email, Name: p.Name})
		}
	}
	if row.DecidedAt != nil {
		d.At = *row.DecidedAt
	}
	return d
}
