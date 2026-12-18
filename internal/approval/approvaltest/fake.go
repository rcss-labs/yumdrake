// Package approvaltest is an in-memory approval.Waiter for step tests.
package approvaltest

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
)

// Opened is a request the fake was given.
type Opened struct {
	Leg       approval.Leg
	Request   approval.Request
	Pending   approval.Pending
	Withdrawn string // the reason, once withdrawn
}

// Fake decides every request with Decide (default: approved by one person).
// Open is idempotent per leg and key, like the real Waiter. Set Block to make
// Wait wait until its context ends or the request is withdrawn, for tests of
// cancel and of approval outside Yumdrake.
type Fake struct {
	// Decide returns the decision for a request; nil approves it as Approver.
	Decide func(approval.Request) approval.Decision
	// Block makes Wait block until ctx ends or Withdraw is called.
	Block bool
	// OpenErr, when set, is returned by Open.
	OpenErr error

	mu       sync.Mutex
	opened   []*Opened
	released map[int64]chan struct{}
}

// Approver is who approves when Decide is nil.
var Approver = approval.Person{UserID: 2, Email: "approver@example.org", Name: "Approver"}

// Opened lists the requests opened so far, in order.
func (f *Fake) Opened() []Opened {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Opened, len(f.opened))
	for i, o := range f.opened {
		out[i] = *o
	}
	return out
}

func (f *Fake) Open(_ context.Context, leg approval.Leg, req approval.Request) (approval.Pending, error) {
	if f.OpenErr != nil {
		return approval.Pending{}, f.OpenErr
	}
	if req.Key == "" {
		return approval.Pending{}, fmt.Errorf("approval request without a key")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, o := range f.opened {
		if o.Leg == leg && o.Request.Key == req.Key {
			return o.Pending, nil
		}
	}
	expires := req.Expires
	if expires == 0 {
		expires = 24 * time.Hour
	}
	p := approval.Pending{ID: int64(len(f.opened) + 1), Key: req.Key, ExpiresAt: time.Now().Add(expires)}
	f.opened = append(f.opened, &Opened{Leg: leg, Request: req, Pending: p})
	if f.released == nil {
		f.released = map[int64]chan struct{}{}
	}
	f.released[p.ID] = make(chan struct{})
	return p, nil
}

func (f *Fake) Wait(ctx context.Context, p approval.Pending) (approval.Decision, error) {
	f.mu.Lock()
	o := f.find(p.ID)
	if o == nil {
		f.mu.Unlock()
		return approval.Decision{}, fmt.Errorf("approval request %d was never opened", p.ID)
	}
	released := f.released[p.ID]
	f.mu.Unlock()
	if f.Block {
		select {
		case <-ctx.Done():
			return approval.Decision{}, ctx.Err()
		case <-released:
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if o.Withdrawn != "" {
		return approval.Decision{Outcome: approval.Cancelled, Comment: o.Withdrawn, At: time.Now()}, nil
	}
	if f.Decide != nil {
		return f.Decide(o.Request), nil
	}
	return approval.Decision{Outcome: approval.Approved, By: []approval.Person{Approver}, At: time.Now()}, nil
}

func (f *Fake) Withdraw(_ context.Context, p approval.Pending, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	o := f.find(p.ID)
	if o == nil || o.Withdrawn != "" {
		return nil
	}
	if reason == "" {
		reason = "withdrawn"
	}
	o.Withdrawn = reason
	close(f.released[p.ID])
	return nil
}

func (f *Fake) find(id int64) *Opened {
	for _, o := range f.opened {
		if o.Pending.ID == id {
			return o
		}
	}
	return nil
}

var _ approval.Waiter = (*Fake)(nil)
