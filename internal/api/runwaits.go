package api

import (
	"fmt"
	"slices"
	"time"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// waitView is one wait of a run on the timeline. Kind is one of store.WaitApproval,
// WaitLock, WaitFreeze, WaitCapacity (stored, run-level: StepID nil, Batch 0)
// or WaitWave (derived: the pause before wave Batch of step StepID). EndedAt is
// nil while the run still waits.
type waitView struct {
	Kind      string     `json:"kind"`
	Reason    string     `json:"reason"`
	StepID    *int64     `json:"step_id"`
	Batch     int        `json:"batch"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
}

// shapeWaits joins the stored run-level waits and the derived wave waits,
// ordered by StartedAt (stable: stored before derived at the same time).
// Always a list.
func shapeWaits(stored []store.RunWait, steps []store.RunStep, legs []store.Leg, now time.Time) []waitView {
	out := make([]waitView, 0, len(stored))
	for _, wait := range stored {
		out = append(out, waitView{
			Kind:      wait.Kind,
			Reason:    wait.Reason,
			StartedAt: wait.StartedAt,
			EndedAt:   wait.EndedAt,
		})
	}
	out = append(out, waveWaits(steps, legs, now)...)
	slices.SortStableFunc(out, func(a, b waitView) int {
		return a.StartedAt.Compare(b.StartedAt)
	})
	return out
}

// waveWaits derives the pauses between the waves of the run's batched steps
// from the legs' times; see the plan for the rule.
func waveWaits(steps []store.RunStep, legs []store.Leg, now time.Time) []waitView {
	out := []waitView{}
	for _, step := range steps {
		if step.BatchSize <= 0 || step.BatchWait <= 0 {
			continue
		}
		stepLegs := []store.Leg{}
		for _, leg := range legs {
			if leg.StepID != nil && *leg.StepID == step.ID {
				stepLegs = append(stepLegs, leg)
			}
		}
		waves := engine.BatchWaves(stepLegs)
		for k := 2; k <= waves; k++ {
			start, ok := waveFinishedAt(stepLegs, k-1)
			if !ok {
				continue
			}
			reason := fmt.Sprintf("%s: batch %d of %d waits after batch %d", step.Name, k, waves, k-1)
			stepID := step.ID
			end, closed, ok := waveWaitEnd(step, stepLegs, k, start, now)
			if !ok {
				continue
			}
			wait := waitView{Kind: store.WaitWave, Reason: reason, StepID: &stepID, Batch: k, StartedAt: start}
			if closed {
				wait.EndedAt = &end
			}
			out = append(out, wait)
		}
	}
	return out
}

// waveWaitEnd decides how the pause before wave k, which began at start (the
// latest finish of wave k-1), ends. closed is false for a wait still open, and
// ok is false when there is no wait to show. The rule, in order:
//  1. The earliest first-try queue time (Try <= 1) of wave k's legs that is not
//     before start ends the wait. Retries are ignored: a re-queue is not the
//     wave opening.
//  2. Else, if every leg of wave k is settled (the run ended or was cancelled
//     during the pause), the wait ends at the earlier of start + BatchWait and
//     the earliest finish of wave k's legs. It is dropped when no leg finished
//     (the wave never opened) or the end would precede start.
//  3. Else, if a leg has Try > 1 it was queued once, so the wave opened: the
//     wait ends at start + BatchWait, even while the retry waits to be queued.
//  4. Else the wait is open while the engine says the wave waits on the clock.
//
// An open wait is never returned once all of wave k's legs are settled.
func waveWaitEnd(step store.RunStep, stepLegs []store.Leg, wave int, start, now time.Time) (end time.Time, closed, ok bool) {
	if queued, found := waveFirstTryQueuedAt(stepLegs, wave, start); found {
		return queued, true, true
	}
	allSettled, retried := true, false
	var earliestFinish *time.Time
	for _, leg := range stepLegs {
		if leg.Batch != wave {
			continue
		}
		if !legSettled(leg) {
			allSettled = false
		}
		if leg.Try > 1 {
			retried = true
		}
		if leg.FinishedAt != nil && (earliestFinish == nil || leg.FinishedAt.Before(*earliestFinish)) {
			earliestFinish = leg.FinishedAt
		}
	}
	opening := start.Add(step.BatchWait)
	switch {
	case allSettled:
		if earliestFinish == nil {
			return time.Time{}, false, false
		}
		end = *earliestFinish
		if opening.Before(end) {
			end = opening
		}
		return end, true, !end.Before(start)
	case retried:
		return opening, true, true
	}
	gate := engine.JudgeBatch(step, stepLegs, wave, now)
	return time.Time{}, false, gate.Verdict == engine.BatchWaiting && !gate.OpensAt.IsZero()
}

// legSettled mirrors the engine's notion of a settled leg (the engine keeps its
// helper unexported), and also counts any leg with a finish time.
func legSettled(leg store.Leg) bool {
	if leg.FinishedAt != nil {
		return true
	}
	switch leg.State {
	case "succeeded", "failed", "skipped", "cancelled", "unknown":
		return true
	}
	return false
}

// waveFinishedAt is the latest finish of wave's legs, and false when the wave has
// no legs or one of them is not finished yet.
func waveFinishedAt(stepLegs []store.Leg, wave int) (time.Time, bool) {
	var latest time.Time
	found := false
	for _, leg := range stepLegs {
		if leg.Batch != wave {
			continue
		}
		if leg.FinishedAt == nil {
			return time.Time{}, false
		}
		if !found || leg.FinishedAt.After(latest) {
			latest = *leg.FinishedAt
		}
		found = true
	}
	return latest, found
}

// waveFirstTryQueuedAt is the earliest queue time of wave's first-try legs that is
// not before start.
func waveFirstTryQueuedAt(stepLegs []store.Leg, wave int, start time.Time) (time.Time, bool) {
	var earliest time.Time
	found := false
	for _, leg := range stepLegs {
		if leg.Batch != wave || leg.Try > 1 || leg.QueuedAt == nil || leg.QueuedAt.Before(start) {
			continue
		}
		if !found || leg.QueuedAt.Before(earliest) {
			earliest = *leg.QueuedAt
		}
		found = true
	}
	return earliest, found
}
