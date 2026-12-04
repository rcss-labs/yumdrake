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
	values := out.Outputs
	var holds func(string) bool
	if g.secrets != nil && anyValue(values) {
		var err error
		if holds, err = g.secrets(ctx, task.Run.Manifest); err != nil {
			env.Log("warn", "The outputs could not be checked against the secrets of the run ("+err.Error()+"), so they were stored empty.")
			values, holds = nil, nil
		}
	}
	settled, lines := outputs.Settle(g.use, values, holds)
	for _, line := range lines {
		env.Log("warn", line)
	}
	out.Outputs = settled
	if names := spec.FixedOutputs(g.use); len(names) > 0 {
		parts := make([]string, 0, len(names))
		for _, name := range names {
			parts = append(parts, fmt.Sprintf("%s=%s", name, settled[name]))
		}
		env.Log("ok", "Outputs: "+strings.Join(parts, ", "))
	}
	return out
}

func anyValue(values map[string]string) bool {
	for _, value := range values {
		if value != "" {
			return true
		}
	}
	return false
}
