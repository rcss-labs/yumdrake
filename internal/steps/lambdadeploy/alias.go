package lambdadeploy

import (
	"context"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
)

// aliasExecutor is the "lambda-alias" executor: it points an existing alias of
// each function the step acts on at an existing version (the plan's
// TargetVersion), only while the alias still points where the plan saw it
// (AliasVersion and AliasWeights; the move is guarded by the RevisionId of the
// leg's own read). A split alias is reset to the one version, which is how a
// stuck canary is rolled back. An alias already on the target alone is left
// as it is and the step succeeds without asking for an approval. Each move is
// one "update-alias" operation with the intent {function, region, alias,
// from, to, from_weights}, which a restore undoes.
//
// IAM actions called: lambda:GetAlias and lambda:UpdateAlias.
type aliasExecutor struct{ x *executor }

// NewAlias returns the "lambda-alias" executor. It takes the same Deps as New.
func NewAlias(d Deps) runner.Executor { return &aliasExecutor{x: New(d).(*executor)} }

// Execute runs the step for one service.
func (a *aliasExecutor) Execute(_ context.Context, env runner.Env, _ queue.Claimed) queue.Outcome {
	env.Log("error", "The lambda-alias step is not built yet.")
	return queue.Outcome{State: "failed", FailureShort: "the lambda-alias step is not built yet"}
}
