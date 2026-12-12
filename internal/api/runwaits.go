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
			if end, found := waveQueuedAt(stepLegs, k, start); found {
				stepID := step.ID
				out = append(out, waitView{Kind: store.WaitWave, Reason: reason, StepID: &stepID, Batch: k, StartedAt: start, EndedAt: &end})
				continue
			}
			if gate := engine.JudgeBatch(step, stepLegs, k, now); gate.Verdict == engine.BatchWaiting && !gate.OpensAt.IsZero() {
				stepID := step.ID
				out = append(out, waitView{Kind: store.WaitWave, Reason: reason, StepID: &stepID, Batch: k, StartedAt: start})
			}
		}
	}
	return out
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

// waveQueuedAt is the earliest queue time of wave's legs that is not before start.
func waveQueuedAt(stepLegs []store.Leg, wave int, start time.Time) (time.Time, bool) {
	var earliest time.Time
	found := false
	for _, leg := range stepLegs {
		if leg.Batch != wave || leg.QueuedAt == nil || leg.QueuedAt.Before(start) {
			continue
		}
		if !found || leg.QueuedAt.Before(earliest) {
			earliest = *leg.QueuedAt
		}
		found = true
	}
	return earliest, found
}
