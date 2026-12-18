package k8s

import (
	"encoding/json"

	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
)

// Names of the task phases (runcode.Task.Phase: 1 to 8 lower-case letters).
const (
	taskInspect = "inspect"
	taskAct     = "act"
	taskCleanup = "cleanup"
)

// legState is what a leg checkpoints. It holds no value, no manifest and no
// credential: only the kept folder's pin, what the tasks reported (kinds,
// names, counts, statuses, replica numbers) and progress.
type legState struct {
	// Inspect is the kept inspect folder as the task confirmed it.
	Inspect      *runcode.KeptOutput `json:"inspect,omitempty"`
	InspectTasks int                 `json:"inspect_tasks,omitempty"`
	// Inspection is read from the inspect folder; once recorded a takeover
	// never inspects again and the act task gets it.
	Inspection *Inspection `json:"inspection,omitempty"`
	// Pending is the approval request's id, for the log and the run page.
	Pending *pendingRef `json:"pending,omitempty"`
	// Decision is set once the change was approved; a takeover then never asks again.
	Decision *decisionRef `json:"decision,omitempty"`
	// ActStarted is recorded before the act task is first run: a takeover
	// then adopts that task and never asks for approval again.
	ActStarted bool `json:"act_started,omitempty"`
	ActTasks   int  `json:"act_tasks,omitempty"`
	// Done says the act task ended successfully and Act holds its folder.
	Done bool        `json:"done,omitempty"`
	Act  *Inspection `json:"act,omitempty"`
	// CleanupTasks counts the cleanup tasks started.
	CleanupTasks int `json:"cleanup_tasks,omitempty"`
	// View is what the run page shows while the leg runs.
	View *View `json:"k8s,omitempty"`
	// InspectPhase, ActPhase and CleanupPhase are the progress RunTask keeps for each task.
	InspectPhase json.RawMessage `json:"inspect_phase,omitempty"`
	ActPhase     json.RawMessage `json:"act_phase,omitempty"`
	CleanupPhase json.RawMessage `json:"cleanup_phase,omitempty"`
}

type pendingRef struct {
	ID  int64  `json:"id"`
	Key string `json:"key"`
}

type decisionRef struct {
	ApprovedBy []string `json:"approved_by,omitempty"`
}
