package resolve

import (
	"context"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// The plans of lambda-alias, lambda-shift and lambda-check. Each fills
// plan.Lambda (a block with function:) or plan.Lambdas (functions:), one
// entry per function the step acts on (spec.Step.LambdaTargets), and adds its
// checks with the step's name; on a several-function service each check name
// ends with " <function>".

// planLambdaAlias checks a lambda-alias step: the alias exists on every
// function, the target version exists (to: version) or the target alias
// points at one version (to: alias), and pins AliasVersion, AliasWeights,
// TargetVersion and InPlace.
func (s *serviceRun) planLambdaAlias(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	plan.Unreadable = true
	s.add(&s.core, checkFunctionExists+" "+step.Name, "failed", "the lambda-alias plan is not built yet")
}

// planLambdaShift checks a lambda-shift step: the alias exists on every
// function and points at one version, the target resolves as for
// lambda-alias (to: step is noted, not read), and the check's alarms exist.
func (s *serviceRun) planLambdaShift(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	plan.Unreadable = true
	s.add(&s.core, checkFunctionExists+" "+step.Name, "failed", "the lambda-shift plan is not built yet")
}

// planLambdaCheck checks a lambda-check step: every function (and the
// qualifier, when the step names one) exists and the alarms exist.
func (s *serviceRun) planLambdaCheck(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	plan.Unreadable = true
	s.add(&s.core, checkFunctionExists+" "+step.Name, "failed", "the lambda-check plan is not built yet")
}
