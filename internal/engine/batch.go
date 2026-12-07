package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// BatchVerdict says whether a wave of a batched step may start its legs.
type BatchVerdict int

const (
	// BatchOpen: the wave may start.
	BatchOpen BatchVerdict = iota
	// BatchWaiting: an earlier wave is still going, or the wait after it has
	// not passed.
	BatchWaiting
	// BatchStopped: an earlier wave did not succeed; the wave will never start.
	BatchStopped
)

// BatchGate is the verdict on one wave.
type BatchGate struct {
	Verdict BatchVerdict
	// OpensAt is set only when the wave waits for the wait to pass (all earlier
	// legs are settled).
	OpensAt time.Time
	// StoppedAt is the wave that did not succeed and Waves the number of waves
	// of the step; both set when stopped.
	StoppedAt, Waves int
	// Reason is the text a skipped leg carries when stopped.
	Reason string
}

// BatchWaves is the number of waves of a step: the highest Leg.Batch (0 for a
// step without batch).
func BatchWaves(stepLegs []store.Leg) int {
	waves := 0
	for _, leg := range stepLegs {
		waves = max(waves, leg.Batch)
	}
	return waves
}

func batchLegSettled(leg store.Leg) bool {
	switch leg.State {
	case "succeeded", "failed", "skipped", "cancelled", "unknown":
		return true
	}
	return false
}

// batchLegPassed says a settled leg lets the next wave start: it succeeded, or it
// failed on a step that allows failure.
func batchLegPassed(step store.RunStep, leg store.Leg) bool {
	return leg.State == "succeeded" || (leg.State == "failed" && step.AllowFailure)
}

// stoppedWave finds the lowest wave below limit whose legs are all settled
// with one that did not pass, and describes it.
func stoppedWave(step store.RunStep, stepLegs []store.Leg, limit int) (wave int, failed []store.Leg) {
	for k := 1; k < limit; k++ {
		var failing []store.Leg
		settled := true
		for _, leg := range stepLegs {
			if leg.Batch != k {
				continue
			}
			if !batchLegSettled(leg) {
				settled = false
				break
			}
			if !batchLegPassed(step, leg) {
				failing = append(failing, leg)
			}
		}
		if settled && len(failing) > 0 {
			return k, failing
		}
	}
	return 0, nil
}

// JudgeBatch says whether the legs of wave may start. A step without batch and
// the first wave are always open. A wave is stopped when an earlier wave has
// all its legs settled and one of them did not pass (see batchLegPassed); it waits
// while any leg of an earlier wave is not settled (running, queued, or pending
// for a retry) and until the wait has passed since the last finish of the wave
// before it. Pure: the caller gives the clock.
func JudgeBatch(step store.RunStep, stepLegs []store.Leg, wave int, now time.Time) BatchGate {
	if wave <= 1 || step.BatchSize == 0 {
		return BatchGate{Verdict: BatchOpen}
	}
	if k, failed := stoppedWave(step, stepLegs, wave); k > 0 {
		names := make([]string, len(failed))
		for i, leg := range failed {
			names[i] = leg.Service + " " + leg.State
		}
		waves := BatchWaves(stepLegs)
		return BatchGate{
			Verdict: BatchStopped, StoppedAt: k, Waves: waves,
			Reason: fmt.Sprintf("not started: batch %d of %d did not succeed (%s)", k, waves, strings.Join(names, ", ")),
		}
	}
	var lastFinish time.Time
	for _, leg := range stepLegs {
		if leg.Batch == 0 || leg.Batch >= wave {
			continue
		}
		if !batchLegSettled(leg) {
			return BatchGate{Verdict: BatchWaiting}
		}
		if leg.Batch == wave-1 && leg.FinishedAt != nil && leg.FinishedAt.After(lastFinish) {
			lastFinish = *leg.FinishedAt
		}
	}
	opensAt := lastFinish.Add(step.BatchWait)
	if now.Before(opensAt) {
		return BatchGate{Verdict: BatchWaiting, OpensAt: opensAt}
	}
	return BatchGate{Verdict: BatchOpen}
}

// NextBatchAt is when the lowest wave that still has a pending leg and waits
// on the clock alone opens; nil when no wave does (a wave waits on running
// legs, is open, or is stopped).
func NextBatchAt(step store.RunStep, stepLegs []store.Leg, now time.Time) *time.Time {
	for wave := 2; wave <= BatchWaves(stepLegs); wave++ {
		pending := false
		for _, leg := range stepLegs {
			if leg.Batch == wave && leg.State == "pending" {
				pending = true
			}
		}
		if !pending {
			continue
		}
		if gate := JudgeBatch(step, stepLegs, wave, now); gate.Verdict == BatchWaiting && !gate.OpensAt.IsZero() {
			return &gate.OpensAt
		}
	}
	return nil
}

// StoppedBatch is the wave that stopped the step: the lowest one that settled
// without all its legs passing and has a wave after it. 0 if none.
func StoppedBatch(step store.RunStep, stepLegs []store.Leg) int {
	if step.BatchSize == 0 {
		return 0
	}
	k, _ := stoppedWave(step, stepLegs, BatchWaves(stepLegs))
	return k
}
