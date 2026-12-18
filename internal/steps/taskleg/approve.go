package taskleg

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
)

// Phases a Verdict names; the caller shows them as its leg's phase.
const (
	PhaseRejected  = "rejected"
	PhaseExpired   = "expired"
	PhaseCancelled = "cancelled"
	PhaseFailed    = "failed"
)

// ApprovalDeps are what Approve needs from the leg's executor.
type ApprovalDeps struct {
	Waiter approval.Waiter
	// Clock paces the poll for a cancel; nil means real time.
	Clock Clock
	// PollEvery is how often the wait looks for a cancel; default 5s.
	PollEvery time.Duration
}

// Verdict is how an approval ended.
type Verdict struct {
	// Approved says the leg carries on; ApprovedBy then names the approvers.
	Approved   bool
	ApprovedBy []string
	// Phase is "rejected", "expired", "cancelled" or "failed" when the leg
	// should show that phase, and "" when it should keep its own (an ended
	// context, or an outcome the opened callback returned).
	Phase string
	// Outcome ends the leg when Approved is false.
	Outcome queue.Outcome
}

// Approve asks for the approval and waits for its decision.
//
// A cancel requested before the request is opened ends the leg cancelled
// without asking. Open is idempotent per leg and request key, so a retried
// leg re-attaches. opened is called with the open request, for the leg to
// checkpoint and show it; an outcome it returns ends Approve with Phase "".
// While waiting, the leg polls for a cancel: a cancel withdraws the request
// and ends the leg cancelled. noun words the rejection ("the apply was
// rejected by X").
func Approve(ctx context.Context, env runner.Env, d ApprovalDeps, leg approval.Leg, req approval.Request, opened func(approval.Pending) *queue.Outcome, noun string) Verdict {
	if d.Clock == nil {
		d.Clock = RealClock()
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	stop := func(phase string, out queue.Outcome) Verdict { return Verdict{Phase: phase, Outcome: out} }

	if env.CancelRequested(ctx) {
		return stop(PhaseCancelled, End("cancelled", "cancelled while waiting for the approval", ""))
	}
	pending, err := d.Waiter.Open(ctx, leg, req)
	if err != nil {
		if ctx.Err() != nil {
			return stop("", End("unknown", "the leg ended while asking for the approval", "the next attempt asks again"))
		}
		env.Log("error", "The approval could not be opened.")
		return stop(PhaseFailed, End("failed", "the approval could not be opened", err.Error()))
	}
	if opened != nil {
		if out := opened(pending); out != nil {
			return stop("", *out)
		}
	}
	env.Log("info", "Waiting for the approval.")
	decision, cancelled, err := await(ctx, env, d, pending)
	if err != nil {
		if cancelled {
			if werr := d.Waiter.Withdraw(context.WithoutCancel(ctx), pending, "the leg was cancelled"); werr != nil {
				env.Log("warn", "The approval request could not be withdrawn: "+werr.Error())
			}
			return stop(PhaseCancelled, End("cancelled", "cancelled while waiting for the approval", "the approval request was withdrawn"))
		}
		if ctx.Err() == nil {
			// Nothing was changed; the request stays open and a retry re-attaches to it.
			env.Log("error", "The wait for the approval failed: "+err.Error())
			return stop(PhaseFailed, End("failed", "the approval wait failed", err.Error()))
		}
		return stop("", End("unknown", "the leg ended while waiting for the approval", "the next attempt waits again"))
	}
	switch decision.Outcome {
	case approval.Approved:
		names := make([]string, 0, len(decision.By))
		for _, p := range decision.By {
			names = append(names, p.Display())
		}
		env.Log("ok", "Approved by "+decision.DecidedBy()+".")
		return Verdict{Approved: true, ApprovedBy: names}
	case approval.Rejected:
		return stop(PhaseRejected, End("failed", noun+" was rejected by "+decision.DecidedBy(), decision.Comment))
	case approval.Expired:
		return stop(PhaseExpired, End("failed", "the approval expired before anyone decided", ""))
	default:
		return stop(PhaseCancelled, End("cancelled", "the approval was cancelled", decision.Comment))
	}
}

// await waits for the decision while polling for a cancel. cancelled says the
// wait ended because a person cancelled the leg.
func await(ctx context.Context, env runner.Env, d ApprovalDeps, p approval.Pending) (decision approval.Decision, cancelled bool, err error) {
	wctx, stop := context.WithCancel(ctx)
	var asked atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if env.CancelRequested(ctx) {
				asked.Store(true)
				stop()
				return
			}
			if d.Clock.Sleep(wctx, d.PollEvery) != nil {
				return
			}
		}
	}()
	decision, err = d.Waiter.Wait(wctx, p)
	stop()
	<-done
	return decision, asked.Load(), err
}
