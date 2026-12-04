package engine

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// timedOutPrefix starts the reason a run-job leg ends with when it waited longer
// than its timeout; it is written on the leg when the child is asked to cancel.
const timedOutPrefix = "timed out after "

// childOutcomes is what settleChildren found.
type childOutcomes struct {
	settled     []ChildSettlement
	cancel      []ChildCancel
	reconciling []int64
}

// settleChildren looks at the run-job legs that wait for a child. A leg whose
// child has ended is settled now: the returned view shows it settled, so the
// decision goes on as it will be once the settlement is stored (dependents of
// the leg start or are skipped, and the run may finish) and one advance does
// all of it. A leg that waited longer than its step's timeout has its child
// cancelled. A child that needs reconciliation keeps the leg waiting.
//
// Nothing here reads the parent's row against the child's: the child's end is
// read from the child, so a restart or a takeover finds the same state and ends
// the leg the same way.
func settleChildren(v View) (View, childOutcomes) {
	var out childOutcomes
	if len(v.Children) == 0 {
		return v, out
	}
	stepsByID := make(map[int64]store.RunStep, len(v.Steps))
	for _, s := range v.Steps {
		stepsByID[s.ID] = s
	}
	cancelRequested := v.Run.CancelRequestedAt != nil || v.Run.CancelRequestedBy != nil
	legs := make([]store.Leg, len(v.Legs))
	copy(legs, v.Legs)
	for i, l := range legs {
		child, waiting := v.Children[l.ID]
		if !waiting || l.Kind != "step" || l.State != legRunning || l.StepID == nil || stepsByID[*l.StepID].Use != "run-job" {
			continue
		}
		step := stepsByID[*l.StepID]
		if isFinalRunState(child.State) {
			state, reason, detail := childResult(child, l, cancelRequested)
			out.settled = append(out.settled, ChildSettlement{LegID: l.ID, State: state, Reason: reason, Detail: detail,
				Outputs: map[string]string{"run": strconv.FormatInt(child.RunID, 10), "result": child.State}})
			legs[i].State, legs[i].FailureShort = state, reason
			continue
		}
		timeout := step.Timeout
		if timeout == 0 {
			timeout = spec.DefaultRunJobTimeout
		}
		if l.StartedAt != nil && !l.CancelRequested && !cancelRequested && v.Now.Sub(*l.StartedAt) > timeout {
			reason := fmt.Sprintf("%s%s: the run it started was cancelled", timedOutPrefix, timeout)
			out.cancel = append(out.cancel, ChildCancel{LegID: l.ID, ChildID: child.RunID, Reason: reason})
			legs[i].CancelRequested, legs[i].FailureShort = true, reason
		}
		if child.State == "needs_reconciliation" {
			out.reconciling = append(out.reconciling, child.RunID)
		}
	}
	v.Legs = legs
	return v, out
}

// childResult maps the end of the child run to the end of the leg: succeeded is
// succeeded; failed (also "Failed afterwards"), partially succeeded and
// cancelled are failed, with a reason that names the child run and says how it
// ended. The child's own automatic restore is the child's business: the leg
// ends as soon as the child is final. A parent that was cancelled ends the leg
// cancelled instead, unless the child had succeeded.
func childResult(child ChildState, leg store.Leg, parentCancelled bool) (state, reason, detail string) {
	// The short reason does not name the started run: anyone who sees the run sees
	// it, and the number follows the visibility rule of the started run. The
	// detail has it, and the API hides the detail from whoever may not look into
	// the job.
	named := fmt.Sprintf("run #%d of job %s", child.RunID, child.Job)
	switch {
	case child.State == "succeeded":
		return legSucceeded, "", child.EndReason // the warnings of a child that had failures allowed
	case strings.HasPrefix(leg.FailureShort, timedOutPrefix):
		return legFailed, leg.FailureShort, fmt.Sprintf("%s was cancelled because the step timed out", named)
	}
	how := strings.ReplaceAll(child.State, "_", " ")
	reason = fmt.Sprintf("job %s %s", child.Job, how)
	detail = fmt.Sprintf("%s %s", named, how)
	if child.EndReason != "" {
		why := strings.TrimRight(child.EndReason, ".")
		reason += ": " + why
		detail += ": " + why
	}
	if parentCancelled {
		return legCancelled, reason, detail
	}
	return legFailed, reason, detail
}

// explain says in the run's wait reason why a run-job leg is not moving: its
// child needs reconciliation. The reason goes away once nothing is.
func (c childOutcomes) explain(v View, d *Decision) {
	if d.NewState != "" || d.WaitReason != "" {
		return
	}
	if len(c.reconciling) > 0 {
		reason := ChildReconcileText(c.reconciling[0])
		if v.Run.WaitReason != reason {
			d.WaitReason = reason
		}
		d.ClearWaitReason = false
		return
	}
	if strings.HasPrefix(v.Run.WaitReason, childReconcilePrefix) {
		d.ClearWaitReason = true
	}
}
