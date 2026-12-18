// Package terragrunt is the "terragrunt-plan" and "terragrunt-apply" steps.
// Yumdrake runs Terragrunt itself, in a one-off Fargate task of a run location
// of the run's account, through run-code's task machinery (runcode.Tasks): the
// repository comes from a git-checkout step's workspace folder, the task's
// AWS identity is the location's task role, and files move only through
// presigned links.
//
// terragrunt-plan runs one plan task and shows, per unit, what would be added,
// changed and destroyed; with expect: no-changes any change fails the leg.
//
// terragrunt-apply runs the same plan task, then:
//   - refuses a plan that destroys something unless allow_destroy is set;
//   - ends succeeded when nothing changes, with no approval asked;
//   - waits for the approval of its approve: field through the approval engine;
//   - runs an apply task that applies exactly the saved plan files at the same
//     commit (the from folder pinned as the plan task read it). It never plans
//     again: a stale plan fails the leg;
//   - gives the Terraform outputs it lists as step outputs.
//
// Plan files and their `show -json` can hold secrets. The task encrypts them
// with a random key of the leg before they leave it; the key is given to the
// task in its start-up script and kept only wrapped by the runner's cipher in
// the leg's checkpoint. The runner reads only the `show -json` files, keeps
// only addresses and counts from them, and deletes the files at the end of the
// leg or with the run's workspace (Admin, Terragrunt, plan file retention).
//
// Both tasks run as operation "run-task", so a restore lists the leg as not
// undone. A cancel stops the plan task and ends the leg while it waits for its
// approval; once the apply task has started, the leg waits for its end.
package terragrunt

import (
	"context"
	"time"

	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
)

// Phases of a leg, as View.Phase shows them.
const (
	PhasePlanning         = "planning"
	PhasePlanned          = "planned" // terragrunt-plan: done
	PhaseNoChanges        = "no_changes"
	PhaseDestroyRefused   = "destroy_refused"
	PhaseAwaitingApproval = "awaiting_approval"
	PhaseRejected         = "rejected"
	PhaseExpired          = "expired"
	PhaseApplying         = "applying"
	PhaseApplied          = "applied"
	PhaseFailed           = "failed"
	PhaseCancelled        = "cancelled"
)

// View is what the run page shows of a leg, in both the leg's checkpoint
// (while it runs, so approvers see the summary) and its result, under the
// key "terragrunt". It holds no plan value, no link and no key.
type View struct {
	Phase   string   `json:"phase"`
	Summary *Summary `json:"summary,omitempty"`
	// ApprovedBy are the approvers once the apply was approved.
	ApprovedBy []string `json:"approved_by,omitempty"`
	// Commit is the commit of the from folder, when the plan knew it.
	Commit string `json:"commit,omitempty"`
}

// Clock lets tests run the waits without real time.
type Clock interface {
	Now() time.Time
	// Sleep waits d or until ctx ends, and returns ctx's error in that case.
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Deps are what both executors need.
type Deps struct {
	// Tasks starts and follows the plan and apply tasks.
	Tasks runcode.Tasks
	// Approvals is the approval engine's Waiter; nil fails every
	// terragrunt-apply leg before its plan task starts.
	Approvals Waiter
	// Cipher wraps the leg's plan key (KeyPurpose).
	Cipher secrets.Cipher
	// Store and Workspace reach the run's workspace, as run-code's.
	Store     runcode.Store
	Workspace runcode.WorkspaceDeps
	Clock     Clock // nil means real time
	// PollEvery is how often a leg waiting for its approval looks for a
	// cancel; default 5s.
	PollEvery time.Duration
}

// NewPlan returns the "terragrunt-plan" executor.
func NewPlan(d Deps) runner.Executor { return &executor{d: withDefaults(d), apply: false} }

// NewApply returns the "terragrunt-apply" executor.
func NewApply(d Deps) runner.Executor { return &executor{d: withDefaults(d), apply: true} }

func withDefaults(d Deps) Deps {
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	return d
}

type executor struct {
	d     Deps
	apply bool
}
