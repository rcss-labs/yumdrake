package lambdadeploy

import (
	"context"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
)

// shiftExecutor is the "lambda-shift" executor: it moves an alias's traffic
// from the version it points at to a target version through the step's
// percentages, all functions of the step in lockstep, waiting one interval at
// each and evaluating the check on the new version (lambdametrics, with the
// ExecutedVersion dimension) during it. A failed check, an alarm, a cancel or
// the timeout puts every alias back on the old version alone before the leg
// ends; when every step passes the aliases end on the new version alone. An
// alias is never left split when the leg ends, except when the runner dies, and
// then the next attempt finishes or reverts from what the operations and the
// checkpoint recorded.
//
// The weight moves are "shift-alias" operations, the move back "revert-alias",
// and the last step (100%) one "update-alias" per function with the intent
// {function, region, alias, from, to}, which a restore undoes.
//
// IAM actions called: lambda:GetAlias, lambda:UpdateAlias,
// cloudwatch:GetMetricData and cloudwatch:DescribeAlarms.
type shiftExecutor struct{ x *executor }

// NewShift returns the "lambda-shift" executor. It takes the same Deps as New.
func NewShift(d Deps) runner.Executor { return &shiftExecutor{x: New(d).(*executor)} }

// Execute runs the step for one service.
func (s *shiftExecutor) Execute(_ context.Context, env runner.Env, _ queue.Claimed) queue.Outcome {
	env.Log("error", "The lambda-shift step is not built yet.")
	return queue.Outcome{State: "failed", FailureShort: "the lambda-shift step is not built yet"}
}
