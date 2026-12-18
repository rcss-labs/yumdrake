package terraducktel

import (
	"fmt"

	"github.com/rcss-labs/yumdrake/internal/queue"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
)

// drive follows the TerraDuckTel run the leg has: wait for the plan, show it,
// then end (plan) or ask for approval and apply (apply).
func (l *leg) drive() queue.Outcome {
	l.log("info", "TerraDuckTel run: "+l.res.RunURL)
	run, out := l.waitPlanned()
	if out != nil {
		return *out
	}
	_ = l.summarize(run) // the error is kept in l.sumErr for the decision
	if !l.x.apply {
		return l.finishPlan()
	}
	return l.applyFlow(run)
}

// read reads the run once. skip is true when the read failed and the caller
// should wait and read again; a non-nil outcome ends the leg.
func (l *leg) read() (run tdt.Run, skip bool, out *queue.Outcome) {
	run, err := l.cl.Run(l.ctx, l.res.RunID)
	if err != nil {
		if l.ctx.Err() != nil {
			return run, false, l.stopped()
		}
		l.failures++
		l.log("warn", "Could not read the TerraDuckTel run: "+errText(err))
		if l.failures >= maxPollFailures {
			o := l.end("unknown", "the TerraDuckTel run could not be read: its state is not known", l.res.RunURL)
			return run, false, &o
		}
		return run, true, nil
	}
	l.failures = 0
	l.res.Status = run.Status
	return run, false, nil
}

func (l *leg) stopped() *queue.Outcome {
	l.env.Log("warn", "Stopped while waiting for TerraDuckTel; the run is left as it is.")
	o := l.end("unknown", "stopped while waiting for the TerraDuckTel run", l.res.RunURL)
	return &o
}

// sleep waits one poll interval; a non-nil outcome ends the leg.
func (l *leg) sleep() *queue.Outcome {
	if err := l.x.d.Clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
		return l.stopped()
	}
	return nil
}

// stop ends the TerraDuckTel run before its apply: rejects it when it awaits
// approval (cancels when TerraDuckTel refuses the reject), cancels it
// otherwise. Done once per leg through Env.Do.
func (l *leg) stop(status, comment string) error {
	_, err := l.env.Do(l.ctx, "stop", "stop:"+fmt.Sprint(l.task.Leg.ID), map[string]string{"run_id": l.res.RunID, "comment": comment}, func() (any, error) {
		if status == tdt.StatusAwaitingApproval {
			err := l.cl.Reject(l.ctx, l.res.RunID, comment)
			if err == nil {
				return nil, nil
			}
			if tdt.StatusOf(err) != 409 {
				return nil, classify(err)
			}
		}
		if err := l.cl.Cancel(l.ctx, l.res.RunID); err != nil {
			return nil, classify(err)
		}
		return nil, nil
	})
	return err
}

// stopThenEnd stops the TerraDuckTel run and ends the leg in state. When the
// stop failed the run may still wait for approval after Yumdrake lets go of
// its lock, so the leg ends unknown and says so.
func (l *leg) stopThenEnd(status, comment, state, short, detail string) queue.Outcome {
	if err := l.stop(status, comment); err != nil {
		l.log("error", "The TerraDuckTel run could not be stopped: "+errText(err))
		return l.end("unknown", short+" (stopping the TerraDuckTel run failed: it may still wait for approval)", detail)
	}
	return l.end(state, short, detail)
}

// failedRun is the outcome of a run TerraDuckTel itself marked failed.
func (l *leg) failedRun(run tdt.Run, short string) queue.Outcome {
	detail := truncate(l.mask(run.ErrorOutput), maxErrorOutput)
	l.log("error", short+": "+l.res.RunURL)
	if detail != "" {
		l.log("error", detail)
	}
	return l.end("failed", short, detail)
}

// cancelBeforeApply ends the TerraDuckTel run because a person cancelled the
// leg. It returns carryOn=true when TerraDuckTel moved to the apply meanwhile.
func (l *leg) cancelBeforeApply(run tdt.Run) (out queue.Outcome, carryOn bool) {
	l.log("warn", "Cancelled; stopping the TerraDuckTel run.")
	if err := l.stop(run.Status, fmt.Sprintf("Cancelled in Yumdrake run #%d", l.task.Leg.RunID)); err != nil {
		if now, readErr := l.cl.Run(l.ctx, l.res.RunID); readErr == nil && (now.Status == tdt.StatusApplying || now.Status == tdt.StatusApplied) {
			l.outside(now, "")
			return queue.Outcome{}, true
		}
		l.log("error", "TerraDuckTel could not be asked to stop the run: "+errText(err))
		return l.end("unknown", "cancelled, but TerraDuckTel could not be asked to stop the run: it may still be waiting", l.res.RunURL), false
	}
	return l.end("cancelled", "cancelled: the TerraDuckTel run was stopped", l.res.RunURL), false
}

// waitPlanned polls until the plan has ended (or the run moved past it).
func (l *leg) waitPlanned() (tdt.Run, *queue.Outcome) {
	planTimeout, _, _ := l.timeouts()
	last := ""
	for {
		run, skip, out := l.read()
		if out != nil {
			return run, out
		}
		if !skip {
			if run.Status != last {
				last = run.Status
				l.log("info", "The TerraDuckTel run is "+run.Status+".")
			}
			switch run.Status {
			case tdt.StatusPlanned, tdt.StatusAwaitingApproval, tdt.StatusApplying, tdt.StatusApplied:
				return run, nil
			case tdt.StatusFailed:
				o := l.failedRun(run, "the TerraDuckTel plan failed")
				return run, &o
			case tdt.StatusCancelled:
				l.log("error", "The TerraDuckTel run was cancelled in TerraDuckTel.")
				o := l.end("failed", "the TerraDuckTel run was cancelled in TerraDuckTel", l.res.RunURL)
				return run, &o
			default:
				if l.env.CancelRequested(l.ctx) {
					o, carryOn := l.cancelBeforeApply(run)
					if !carryOn {
						return run, &o
					}
				}
				if l.x.d.Clock.Now().Sub(l.cp.PlanStarted) > planTimeout {
					l.log("warn", "The plan is taking too long; cancelling the TerraDuckTel run.")
					short := fmt.Sprintf("the TerraDuckTel plan did not finish within %s: the run was cancelled", planTimeout)
					if err := l.stop(run.Status, "Yumdrake: plan timed out"); err != nil {
						short = fmt.Sprintf("the TerraDuckTel plan did not finish within %s (cancelling it failed: it may still be going)", planTimeout)
					}
					o := l.end("failed", short, l.res.RunURL)
					return run, &o
				}
			}
		}
		if out := l.sleep(); out != nil {
			return run, out
		}
	}
}

// finishPlan judges the plan of a terraducktel-plan step.
func (l *leg) finishPlan() queue.Outcome {
	if l.sumErr != nil {
		return l.end("failed", "the plan of the TerraDuckTel run could not be read", errText(l.sumErr))
	}
	total := l.res.Add + l.res.Change + l.res.Destroy
	if l.plan.Expect == "no-changes" && total > 0 {
		short := fmt.Sprintf("expected no changes, but the plan has %d to add, %d to change, %d to destroy", l.res.Add, l.res.Change, l.res.Destroy)
		l.log("error", short+": "+l.res.RunURL)
		return l.end("failed", short, l.res.RunURL)
	}
	l.log("ok", "The plan is ready: "+l.res.RunURL)
	return l.end("succeeded", "", "")
}
