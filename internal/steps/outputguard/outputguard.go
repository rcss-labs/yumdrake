// Package outputguard puts the outputs of the actions other than run-code
// through the same checks as the outputs of a run-code step. An executor
// reports what it did or found; the guard around it settles those values
// (see outputs.Settle) before the runner stores them with the succeeded leg,
// so no executor can store a value past the limits, one that holds a secret of
// the run, or one that holds a signed link, and none has to remember to.
package outputguard

import (
	"context"
	"fmt"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/outputs"
)

// SecretCheck returns, for the manifest of a run, the function that says
// whether a text holds the value of a secret the run uses; nil means the run
// has none. An error must never hold a secret value.
type SecretCheck func(ctx context.Context, manifestJSON []byte) (func(string) bool, error)

// Guard wraps the executor of an action that has fixed outputs. secrets may be
// nil (no check can be made, as in a runner without Secrets Manager).
func Guard(use string, inner runner.Executor, secrets SecretCheck) runner.Executor {
	return &guarded{use: use, inner: inner, secrets: secrets}
}

type guarded struct {
	use     string
	inner   runner.Executor
	secrets SecretCheck
}

// Execute runs the action and settles its outputs. Only a succeeded leg has any,
// and an output that cannot be kept never fails a leg that did its work.
func (g *guarded) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	out := g.inner.Execute(ctx, env, task)
	if out.State != "succeeded" || task.Leg.Kind != "step" {
		out.Outputs = nil
		return out
	}
	// The secrets of the run are read only if a value from outside is there to
	// compare (see outputs.Settle).
	var secrets func() (func(string) bool, error)
	if g.secrets != nil {
		secrets = func() (func(string) bool, error) { return g.secrets(ctx, task.Run.Manifest) }
	}
	do := stepDo(task)
	settled, lines := outputs.Settle(g.use, do, out.Outputs, secrets)
	for _, line := range lines {
		env.Log("warn", line)
	}
	out.Outputs = settled
	if names := spec.FixedOutputs(g.use, do); len(names) > 0 {
		parts := make([]string, 0, len(names))
		for _, name := range names {
			if value, stored := settled[name]; stored {
				parts = append(parts, fmt.Sprintf("%s=%s", name, value))
			}
		}
		env.Log("ok", "Outputs: "+strings.Join(parts, ", "))
	}
	return out
}

// stepDo is the do value of the step a leg belongs to, read from the plan the
// run pinned ("" when the step has none or the plan cannot be read): an action
// whose outputs depend on it (rds-action) is settled by it.
func stepDo(task queue.Claimed) string {
	if task.Step == nil {
		return ""
	}
	plan, ok := manifest.StepPlanOf(task.Run.Manifest, task.Leg.Service, task.Step.Name)
	if !ok {
		return ""
	}
	return plan.Do
}
