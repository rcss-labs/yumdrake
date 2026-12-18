package terraducktel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
)

const approvalKey = "apply"

const outsideReviewerFallback = "someone in TerraDuckTel"

// outside records an approval made in TerraDuckTel instead of Yumdrake.
func (l *leg) outside(run tdt.Run, _ string) {
	who := run.ReviewerID
	if who == "" {
		who = outsideReviewerFallback
	}
	l.res.ApprovedOutside = who
	l.cp.ApprovedOutside = who
	l.log("warn", fmt.Sprintf("Approved in TerraDuckTel by %s, not through Yumdrake; carrying on.", who))
	l.save()
}

// applyFlow decides what to do with a finished plan of an apply run.
func (l *leg) applyFlow(run tdt.Run) queue.Outcome {
	if run.Status == tdt.StatusApplying || run.Status == tdt.StatusApplied {
		if l.res.ApprovedBy == "" && l.res.ApprovedOutside == "" {
			l.settleApproval(run)
		}
		return l.applyWait()
	}
	if l.sumErr != nil {
		return l.stopThenEnd(run.Status, fmt.Sprintf("Yumdrake run #%d: the plan could not be read", l.task.Leg.RunID),
			"failed", "the plan of the TerraDuckTel run could not be read, so it was not approved", errText(l.sumErr))
	}
	switch {
	case l.res.Destroy > 0 && !l.plan.AllowDestroy:
		short := fmt.Sprintf("the plan destroys %d resources and allow_destroy is not set: the TerraDuckTel run was rejected", l.res.Destroy)
		if err := l.stop(run.Status, fmt.Sprintf("Yumdrake run #%d: destroy not allowed", l.task.Leg.RunID)); err != nil {
			short = fmt.Sprintf("the plan destroys %d resources and allow_destroy is not set (rejecting the run failed: it may still wait in TerraDuckTel)", l.res.Destroy)
		}
		l.log("error", short)
		return l.end("failed", short, l.res.RunURL)
	case l.res.Add+l.res.Change+l.res.Destroy == 0:
		if err := l.stop(run.Status, "no changes"); err != nil {
			l.log("warn", "The run with no changes could not be closed in TerraDuckTel: "+errText(err))
		}
		l.log("ok", "The plan has no changes; nothing to approve or apply.")
		return l.end("succeeded", "", "")
	case run.Status != tdt.StatusAwaitingApproval:
		short := "the TerraDuckTel run ended at " + run.Status + " with changes, so it cannot be approved"
		l.log("error", short)
		return l.end("failed", short, l.res.RunURL)
	}
	return l.approvalFlow(run)
}

type waited struct {
	decision approval.Decision
	err      error
}

// openApproval opens the Yumdrake request for the leg, or returns the one an
// earlier attempt opened (Open is idempotent per leg and key).
func (l *leg) openApproval() (approval.Pending, error) {
	_, approvalTimeout, _ := l.timeouts()
	return l.x.d.Approval.Open(l.ctx, approval.Leg{RunID: l.task.Leg.RunID, LegID: l.task.Leg.ID}, approval.Request{
		Key:     approvalKey,
		From:    spec.Approvers{Groups: l.plan.ApproverGroups, Users: l.plan.ApproverUsers},
		Expires: approvalTimeout,
		Title:   "Apply Terraform changes to " + l.plan.WorkspaceName,
		Summary: l.mask(l.summary),
		Link:    l.res.RunURL,
	})
}

// settleApproval records who approved a run that was already applying when
// the leg started. After a restart in the approval phase the answer may be a
// Yumdrake approver (the approve operation is done) or someone in
// TerraDuckTel, in which case the Yumdrake request an earlier attempt opened
// is withdrawn.
func (l *leg) settleApproval(run tdt.Run) {
	if l.cp.Phase != phaseApproval || l.x.d.Approval == nil {
		l.outside(run, "")
		return
	}
	key := "approve:" + strconv.FormatInt(l.task.Leg.ID, 10)
	if ops, err := l.env.Ops(l.ctx); err == nil {
		for _, op := range ops {
			if op.Key != key || op.State != "done" {
				continue
			}
			var result struct {
				By string `json:"approved_by"`
			}
			_ = json.Unmarshal(op.Result, &result)
			if result.By == "" {
				result.By = "a Yumdrake approver"
			}
			l.res.ApprovedBy, l.cp.ApprovedBy = result.By, result.By
			l.log("info", "Approved in Yumdrake by "+result.By+" before a restart; the TerraDuckTel run is applying.")
			l.save()
			return
		}
	}
	l.outside(run, "")
	pending, err := l.openApproval()
	if err != nil {
		l.log("warn", "The approval request an earlier attempt opened could not be found to withdraw it: "+errText(err))
		return
	}
	if err := l.x.d.Approval.Withdraw(l.ctx, pending, "approved in TerraDuckTel by "+l.res.ApprovedOutside); err != nil {
		l.log("warn", "The approval request could not be withdrawn: "+errText(err))
	}
}

// approvalFlow asks for a Yumdrake approval and waits for it, polling
// TerraDuckTel meanwhile so an approval made there is seen at once.
func (l *leg) approvalFlow(run tdt.Run) queue.Outcome {
	short := fmt.Sprintf("Yumdrake run #%d", l.task.Leg.RunID)
	if l.x.d.Approval == nil {
		l.log("error", "No approval engine is available; the TerraDuckTel run is being rejected.")
		return l.stopThenEnd(run.Status, short+": no approval is possible", "failed", "no approval engine is available: the TerraDuckTel run was rejected", l.res.RunURL)
	}
	_, approvalTimeout, _ := l.timeouts()
	if l.cp.ApprovalStarted.IsZero() {
		l.cp.ApprovalStarted = l.x.d.Clock.Now()
	}
	l.cp.Phase = phaseApproval
	l.save()
	pending, err := l.openApproval()
	if err != nil {
		if l.ctx.Err() != nil {
			return *l.stopped()
		}
		l.log("error", "Approval could not be asked for: "+errText(err))
		return l.stopThenEnd(run.Status, short+": approval could not be asked for", "failed", "approval could not be asked for: the TerraDuckTel run was rejected", errText(err))
	}
	l.log("info", "Waiting for approval in Yumdrake.")

	waitCtx, cancelWait := context.WithCancel(l.ctx)
	results := make(chan waited, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		d, err := l.x.d.Approval.Wait(waitCtx, pending)
		results <- waited{d, err}
	}()
	defer func() {
		cancelWait()
		<-done
	}()
	withdraw := func(reason string) {
		if err := l.x.d.Approval.Withdraw(l.ctx, pending, reason); err != nil {
			l.log("warn", "The approval request could not be withdrawn: "+errText(err))
		}
	}

	for {
		cur, skip, out := l.read()
		if out != nil {
			return *out // the request stays open
		}
		if !skip {
			switch cur.Status {
			case tdt.StatusApplying, tdt.StatusApplied:
				l.outside(cur, "")
				withdraw("approved in TerraDuckTel by " + l.res.ApprovedOutside)
				return l.applyWait()
			case tdt.StatusFailed:
				withdraw("the TerraDuckTel run failed")
				return l.failedRun(cur, "the TerraDuckTel run failed while waiting for approval")
			case tdt.StatusCancelled:
				withdraw("the TerraDuckTel run was cancelled")
				l.log("error", "The TerraDuckTel run was cancelled in TerraDuckTel while waiting for approval.")
				return l.end("failed", "the TerraDuckTel run was cancelled in TerraDuckTel while waiting for approval", l.res.RunURL)
			}
			if l.env.CancelRequested(l.ctx) {
				withdraw("cancelled in Yumdrake")
				out, carryOn := l.cancelBeforeApply(cur)
				if !carryOn {
					return out
				}
				return l.applyWait()
			}
			if l.x.d.Clock.Now().Sub(l.cp.ApprovalStarted) > approvalTimeout {
				withdraw("nobody approved in time")
				l.log("error", "Nobody approved within "+approvalTimeout.String()+"; the TerraDuckTel run is being rejected.")
				return l.stopThenEnd(cur.Status, short+": nobody approved in time", "failed",
					fmt.Sprintf("nobody approved within %s: the TerraDuckTel run was rejected", approvalTimeout), l.res.RunURL)
			}
		}
		select {
		case w := <-results:
			if out, handled := l.decided(w, cur, short); handled {
				return out
			}
			// approved: the run is approved and applying.
			return l.applyWait()
		default:
		}
		if out := l.sleep(); out != nil {
			return *out
		}
	}
}

// decided handles the end of the Yumdrake request. handled=false means it was
// approved and TerraDuckTel's run was approved too (carry on).
func (l *leg) decided(w waited, cur tdt.Run, short string) (queue.Outcome, bool) {
	if w.err != nil {
		if l.ctx.Err() != nil {
			return *l.stopped(), true
		}
		l.log("error", "The approval could not be read: "+errText(w.err))
		return l.end("unknown", "the approval could not be read: the TerraDuckTel run still waits", errText(w.err)), true
	}
	if cur.Status == "" {
		// The last read failed: reject rather than cancel (stop falls back to
		// a cancel when the run no longer awaits approval).
		cur.Status = tdt.StatusAwaitingApproval
	}
	by := w.decision.DecidedBy()
	switch w.decision.Outcome {
	case approval.Approved:
		return l.approve(by, cur)
	case approval.Rejected:
		l.log("error", "Rejected in Yumdrake by "+by+"; the TerraDuckTel run is being rejected.")
		return l.stopThenEnd(cur.Status, fmt.Sprintf("%s: rejected in Yumdrake by %s", short, by), "failed",
			"rejected in Yumdrake by "+by+": the TerraDuckTel run was rejected", l.res.RunURL), true
	case approval.Expired:
		l.log("error", "The approval expired; the TerraDuckTel run is being rejected.")
		return l.stopThenEnd(cur.Status, short+": the approval expired", "failed", "the approval expired: the TerraDuckTel run was rejected", l.res.RunURL), true
	default:
		l.log("warn", "The approval was cancelled; the TerraDuckTel run is being stopped.")
		return l.stopThenEnd(cur.Status, short+": the approval was cancelled", "cancelled", "the approval was cancelled: the TerraDuckTel run was stopped", l.res.RunURL), true
	}
}

// approve approves the TerraDuckTel run on behalf of the Yumdrake approver.
func (l *leg) approve(by string, cur tdt.Run) (queue.Outcome, bool) {
	comment := fmt.Sprintf("Approved in Yumdrake by %s for run #%d", by, l.task.Leg.RunID)
	_, err := l.env.Do(l.ctx, "approve", "approve:"+strconv.FormatInt(l.task.Leg.ID, 10), map[string]string{"run_id": l.res.RunID, "comment": comment}, func() (any, error) {
		if err := l.cl.Approve(l.ctx, l.res.RunID, comment); err != nil {
			return nil, classify(err)
		}
		return map[string]string{"approved_by": by}, nil
	})
	if err != nil {
		// Did it take effect anyway (a restart, or an approval in TerraDuckTel at once)?
		now, readErr := l.cl.Run(l.ctx, l.res.RunID)
		if readErr != nil || (now.Status != tdt.StatusApplying && now.Status != tdt.StatusApplied) {
			l.log("error", "TerraDuckTel did not take the approval: "+errText(err))
			state := "failed"
			if !definite(err) || errors.Is(err, context.Canceled) {
				state = "unknown"
			}
			return l.end(state, "the approval in Yumdrake could not be passed on to TerraDuckTel", errText(err)), true
		}
	}
	l.res.ApprovedBy = by
	l.cp.ApprovedBy = by
	l.log("info", "Approved in Yumdrake by "+by+"; approved the TerraDuckTel run.")
	return queue.Outcome{}, false
}

// applyWait follows the apply to its end. TerraDuckTel cannot cancel an
// apply, so a cancel only changes what the log says.
func (l *leg) applyWait() queue.Outcome {
	_, _, applyTimeout := l.timeouts()
	l.res.NotUndone = true
	if l.cp.ApplyStarted.IsZero() {
		l.cp.ApplyStarted = l.x.d.Clock.Now()
	}
	l.cp.Phase = phaseApply
	l.save()
	l.log("info", "Applying.")
	warned := false
	for {
		run, skip, out := l.read()
		if out != nil {
			return *out
		}
		if !skip {
			switch run.Status {
			case tdt.StatusApplied:
				l.log("ok", "The apply finished: "+l.res.RunURL)
				return l.end("succeeded", "", "")
			case tdt.StatusFailed:
				return l.failedRun(run, "the TerraDuckTel apply failed (changes may be partly applied)")
			case tdt.StatusCancelled:
				l.log("error", "The TerraDuckTel run was cancelled in TerraDuckTel during the apply.")
				return l.end("failed", "the TerraDuckTel run was cancelled in TerraDuckTel during the apply", l.res.RunURL)
			}
		}
		if !warned && l.env.CancelRequested(l.ctx) {
			warned = true
			l.log("warn", "TerraDuckTel cannot cancel an apply; waiting for it to finish.")
		}
		if l.x.d.Clock.Now().Sub(l.cp.ApplyStarted) > applyTimeout {
			l.log("error", "The apply is taking too long; it cannot be cancelled and may still be running.")
			return l.end("unknown", fmt.Sprintf("the apply did not finish within %s: it cannot be cancelled and may still be running", applyTimeout), l.res.RunURL)
		}
		if out := l.sleep(); out != nil {
			return *out
		}
	}
}
