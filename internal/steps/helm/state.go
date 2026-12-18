package helm

import (
	"encoding/json"

	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
)

// Names of the two task phases.
const (
	taskInspect = "inspect"
	taskAct     = "act"
)

// legState is what a leg checkpoints. It holds no value, no manifest and no
// credential: only the kept entries' pins, the summary, the meta and progress.
type legState struct {
	// Inspect is the kept inspect folder as the task confirmed it.
	Inspect      *runcode.KeptOutput `json:"inspect,omitempty"`
	InspectTasks int                 `json:"inspect_tasks,omitempty"`
	// Summary and Meta are read from the inspect folder; once both are
	// recorded a takeover never inspects again.
	Summary *Summary `json:"summary,omitempty"`
	Meta    *Meta    `json:"meta,omitempty"`
	// Pending is the approval request's id, for the log and the run page.
	Pending *pendingRef `json:"pending,omitempty"`
	// Decision is set once the change was approved; a takeover then never asks again.
	Decision *decisionRef `json:"decision,omitempty"`
	// ActStarted is recorded before the act task is first run: a takeover
	// then adopts that task and never asks for approval again.
	ActStarted bool `json:"act_started,omitempty"`
	ActTasks   int  `json:"act_tasks,omitempty"`
	// Done says the act task ended successfully; Revision is the release's
	// revision after it.
	Done     bool `json:"done,omitempty"`
	Revision int  `json:"revision,omitempty"`
	// View is what the run page shows while the leg runs.
	View *View `json:"helm,omitempty"`
	// InspectPhase and ActPhase are the progress RunTask keeps for each task.
	InspectPhase json.RawMessage `json:"inspect_phase,omitempty"`
	ActPhase     json.RawMessage `json:"act_phase,omitempty"`
}

type pendingRef struct {
	ID  int64  `json:"id"`
	Key string `json:"key"`
}

type decisionRef struct {
	ApprovedBy []string `json:"approved_by,omitempty"`
}
