package terragrunt

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/rcss-labs/yumdrake/internal/runner"
)

// phaseEnv is the Env a task phase gets: RunTask calls Resume and Checkpoint
// with its own progress, which is kept inside the leg's own checkpoint under
// the phase's name, so the two phases and the leg never overwrite each other.
// Everything else (log, operations, cancel flag) is the leg's.
type phaseEnv struct {
	runner.Env
	st    *sharedState
	phase string // phasePlan or phaseApply
}

const (
	taskPlan  = "plan"
	taskApply = "apply"
	// taskOutput reads the outputs of a plan that changes nothing.
	taskOutput = "output"
)

func (e phaseEnv) slot(s *legState) *json.RawMessage {
	switch e.phase {
	case taskApply:
		return &s.ApplyPhase
	case taskOutput:
		return &s.OutputPhase
	}
	return &s.PlanPhase
}

func (e phaseEnv) Resume(v any) (bool, error) {
	state := e.st.get()
	raw := *e.slot(&state)
	if len(raw) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return true, fmt.Errorf("decode checkpoint: %w", err)
	}
	return true, nil
}

func (e phaseEnv) Checkpoint(ctx context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode checkpoint: %w", err)
	}
	state := e.st.update(func(s *legState) { *e.slot(s) = raw })
	return e.Env.Checkpoint(ctx, state)
}
