package terragrunt

import (
	"encoding/json"

	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
)

const (
	taskPlan  = "plan"
	taskApply = "apply"
	// taskOutput reads the outputs of a plan that changes nothing.
	taskOutput = "output"
)

// phaseEnv is the Env a task phase gets: RunTask's own progress is kept
// inside the leg's checkpoint under the phase's name, so the phases and the
// leg never overwrite each other.
func (l *legRun) phaseEnv(phase string) taskleg.PhaseEnv[legState] {
	return taskleg.PhaseEnv[legState]{Env: l.env, State: l.st, Slot: func(s *legState) *json.RawMessage {
		switch phase {
		case taskApply:
			return &s.ApplyPhase
		case taskOutput:
			return &s.OutputPhase
		}
		return &s.PlanPhase
	}}
}
