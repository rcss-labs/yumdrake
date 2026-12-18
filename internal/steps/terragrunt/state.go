package terragrunt

import (
	"encoding/json"
	"sync"

	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
)

// legState is what a leg checkpoints. It never holds the plan key in the
// clear: WrappedKey is the key sealed by the runner's cipher.
type legState struct {
	// WrappedKey is the plan key wrapped for KeyPurpose, checkpointed before
	// any task starts.
	WrappedKey []byte `json:"wrapped_key,omitempty"`
	// Plan is the kept plans folder as the plan task confirmed it; once it is
	// recorded a takeover never plans again.
	Plan      *runcode.KeptOutput `json:"plan,omitempty"`
	PlanTasks int                 `json:"plan_tasks,omitempty"`
	// Pending is the approval request's id, for the log and the run page.
	Pending *pendingRef `json:"pending,omitempty"`
	// Decision is set once the approval was granted; a takeover then never asks again.
	Decision *decisionRef `json:"decision,omitempty"`
	// ApplyStarted is recorded before the apply task is first run: a takeover
	// then adopts that task and never asks for approval again.
	ApplyStarted bool `json:"apply_started,omitempty"`
	ApplyTasks   int  `json:"apply_tasks,omitempty"`
	// Applied says the apply task ended successfully; Outputs is its kept outputs file.
	Applied bool                `json:"applied,omitempty"`
	Outputs *runcode.KeptOutput `json:"outputs,omitempty"`
	// View is what the run page shows while the leg runs.
	View *View `json:"terragrunt,omitempty"`
	// PlanPhase and ApplyPhase are the progress RunTask keeps for each task.
	OutputPhase json.RawMessage `json:"output_phase,omitempty"`
	OutputTasks int             `json:"output_tasks,omitempty"`
	PlanPhase   json.RawMessage `json:"plan_phase,omitempty"`
	ApplyPhase  json.RawMessage `json:"apply_phase,omitempty"`
}

type pendingRef struct {
	ID  int64  `json:"id"`
	Key string `json:"key"`
}

type decisionRef struct {
	ApprovedBy []string `json:"approved_by,omitempty"`
}

// sharedState is the leg's state, shared with the phase wrappers.
type sharedState struct {
	mu sync.Mutex
	s  legState
}

// update changes the state and returns a copy to checkpoint.
func (s *sharedState) update(change func(*legState)) legState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if change != nil {
		change(&s.s)
	}
	return s.s
}

func (s *sharedState) get() legState { return s.update(nil) }
