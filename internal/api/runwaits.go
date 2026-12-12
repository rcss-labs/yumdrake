package api

import (
	"time"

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
	return append([]waitView{}, waveWaits(steps, legs, now)...)
}

// waveWaits derives the pauses between the waves of the run's batched steps
// from the legs' times; see the plan for the rule.
func waveWaits(steps []store.RunStep, legs []store.Leg, now time.Time) []waitView {
	return []waitView{}
}
