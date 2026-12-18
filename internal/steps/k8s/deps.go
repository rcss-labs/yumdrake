package k8s

import (
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
)

// Deps are what the k8s executors need.
type Deps struct {
	// Tasks starts and follows the inspect, act and cleanup tasks.
	Tasks runcode.Tasks
	// Approvals is the approval engine's Waiter; nil fails every leg that
	// carries approve: before any task starts.
	Approvals approval.Waiter
	// Store and Workspace reach the run's workspace, as run-code's.
	Store     runcode.Store
	Workspace runcode.WorkspaceDeps
	// Clock paces the waits; nil means real time.
	Clock taskleg.Clock
	// PollEvery is how often a leg waiting for its approval looks for a
	// cancel; default 5s.
	PollEvery time.Duration
}

// New returns the executor of one k8s-* step (spec.ActionK8s*); every k8s
// step shares the one leg, which reads the step's use from its plan.
func New(d Deps, use string) runner.Executor { return newExecutor(d, use) }
