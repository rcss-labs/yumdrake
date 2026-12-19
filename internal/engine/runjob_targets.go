package engine

import (
	"encoding/json"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// The targets other than a service's task definition and config files whose
// state a started job's plan records as the state it expects to find and
// replace: a Lambda alias (lambda-deploy, lambda-alias, lambda-shift, for each
// function of the step) and the version and origin of a
// CloudFront distribution (cf-origin). For each, rebaseOnTree takes the state
// from the last done operation of the tree on that target, but only from an
// operation that recorded the resulting state itself; one that did not leaves
// the planning-time state, and the child's step refuses it as before.
//
// Only that record is rebased. A pin that chooses what the child uses (the S3
// objects a get reads or a delete removes, the package a lambda-deploy sends) is
// what the approver approved and is never rebased: a started job that must read
// what an earlier job wrote to S3 is refused, or uses the version it planned.

// treeTargetOperations are the operation names these targets are changed by.
var treeTargetOperations = []string{"update-alias", "revert-alias", "update-origin"}

// targetState is what the tree's done operations left, in the order they were done.
type targetState struct {
	alias   map[string]string // function, region and alias -> the version it points at
	version map[string]string // distribution -> the configuration version, "" when an update did not record one
	origin  map[string]string // distribution and behaviour -> the origin it uses
}

func newTargetState(ops []store.TreeOperation) targetState {
	state := targetState{alias: map[string]string{}, version: map[string]string{}, origin: map[string]string{}}
	for _, op := range ops {
		switch op.Name {
		case "update-alias", "revert-alias": // a revert leaves the alias at the version it was moved back to
			var moved struct{ Function, Region, Alias, To string }
			if json.Unmarshal(op.Intent, &moved) == nil && moved.Function != "" && moved.Alias != "" && moved.To != "" {
				state.alias[moved.Function+"\x00"+moved.Region+"\x00"+moved.Alias] = moved.To
			}
		case "update-origin":
			var switched struct {
				Distribution, Behaviour, To string
			}
			var result struct{ ETag string }
			if json.Unmarshal(op.Intent, &switched) != nil || switched.Distribution == "" || switched.Behaviour == "" || switched.To == "" {
				continue
			}
			_ = json.Unmarshal(op.Result, &result)
			// Whatever the update left the configuration at is the version of the
			// distribution, for every behaviour; no version recorded means it is unknown.
			state.version[switched.Distribution] = result.ETag
			state.origin[switched.Distribution+"\x00"+switched.Behaviour] = switched.To
		}
	}
	return state
}

// rebase returns the step plans with the state of each target they expect to
// find replaced by what the tree left there. The slice and the plans it holds are
// copied, never changed in place.
func (s targetState) rebase(steps []manifest.StepPlan) []manifest.StepPlan {
	if len(steps) == 0 {
		return steps
	}
	out := make([]manifest.StepPlan, len(steps))
	copy(out, steps)
	for i := range out {
		step := &out[i]
		switch {
		case isAliasMovingLambdaStep(step.Use) && (step.Lambda != nil || len(step.Lambdas) > 0):
			s.rebaseAlias(step)
		case step.Use == "cf-origin" && step.CFOrigin != nil:
			s.rebaseOrigin(step)
		}
	}
	return out
}

// isAliasMovingLambdaStep says the step's plan pins the alias it moves.
func isAliasMovingLambdaStep(use string) bool {
	return use == "lambda-deploy" || use == "lambda-alias" || use == "lambda-shift"
}

// rebaseAlias takes, for each function of the step, the version its alias
// points at from what the tree left there, and with it that the alias is no
// longer split. For lambda-alias and lambda-shift it says again whether the
// alias is already where the step points it.
func (s targetState) rebaseAlias(step *manifest.StepPlan) {
	if step.Lambda != nil {
		lambda := s.rebasedLambda(step.Use, *step.Lambda)
		step.Lambda = &lambda
	}
	if len(step.Lambdas) > 0 {
		lambdas := make([]manifest.PlannedLambda, len(step.Lambdas))
		for i, lambda := range step.Lambdas {
			lambdas[i] = s.rebasedLambda(step.Use, lambda)
		}
		step.Lambdas = lambdas
	}
}

func (s targetState) rebasedLambda(use string, lambda manifest.PlannedLambda) manifest.PlannedLambda {
	to, ok := s.alias[lambda.Function+"\x00"+lambda.Region+"\x00"+lambda.Alias]
	if !ok || lambda.Alias == "" {
		return lambda
	}
	lambda.AliasVersion, lambda.AliasWeights = to, nil
	if use != "lambda-deploy" && lambda.TargetVersion != "" {
		lambda.InPlace = lambda.AliasVersion == lambda.TargetVersion
	}
	return lambda
}

// rebaseOrigin takes the configuration version the tree's last update of the
// distribution left, and the origin the tree switched the behaviour to.
func (s targetState) rebaseOrigin(step *manifest.StepPlan) {
	pin := *step.CFOrigin
	version := s.version[step.Distribution]
	if version == "" { // no update of this distribution by the tree, or one that recorded no version
		return
	}
	pin.ETag = version
	if now, ok := s.origin[step.Distribution+"\x00"+pin.Behaviour]; ok && now != pin.Now {
		if now == pin.Target {
			pin.NowGroup = pin.TargetGroup
		} else {
			pin.NowGroup = false
		}
		pin.Now = now
	}
	pin.Unchanged = pin.Now == pin.Target
	step.CFOrigin = &pin
}
