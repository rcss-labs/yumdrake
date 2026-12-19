package spec

import (
	"slices"
)

// validateLambdaSteps checks what the Lambda steps of a job say about each
// other: where a lambda-shift gets its target version from, and that no two
// steps move one alias.
func validateLambdaSteps(job Job, add addProblem) {
	byName := map[string]Step{}
	for _, step := range job.Steps {
		if _, dup := byName[step.Name]; !dup {
			byName[step.Name] = step
		}
	}
	for _, step := range job.Steps {
		if step.Use == ActionLambdaShift && step.Lambda != nil && step.Lambda.To != nil && step.Lambda.To.Step != "" {
			validateShiftTargetStep(step, byName, add)
		}
	}
	validateOneAliasChanger(job, add)
}

// validateShiftTargetStep checks a lambda-shift's to.step: a lambda-deploy of
// the same group that the shift needs, and that does not move the shift's alias.
func validateShiftTargetStep(shift Step, byName map[string]Step, add addProblem) {
	name := shift.Lambda.To.Step
	deploy, known := byName[name]
	switch {
	case !known:
		add(shift.Line, "step %q shifts to step %q, which is not a step of this job", shift.Name, name)
	case deploy.Use != "lambda-deploy":
		add(shift.Line, "step %q shifts to step %q, which uses %s: it must be a lambda-deploy step", shift.Name, name, deploy.Use)
	case deploy.Group != shift.Group:
		add(shift.Line, "step %q shifts to step %q, which is of group %q, not %q: it must be a step of the same group", shift.Name, name, deploy.Group, shift.Group)
	case !slices.ContainsFunc(shift.Needs, func(need Need) bool { return need.Step == name }):
		add(shift.Line, "step %q shifts to the version of step %q, which it must list in needs", shift.Name, name)
	case deploy.Alias != "" && deploy.Alias == shift.Alias:
		add(shift.Line, "step %q shifts alias %q to the version step %q publishes, but step %q already moves alias %q: leave alias out of the deploy, or shift another alias", shift.Name, shift.Alias, name, name, shift.Alias)
	}
}

// validateOneAliasChanger refuses two steps of a group that both move the same
// alias of the same function: lambda-deploy with alias, lambda-alias and
// lambda-shift each plan against the state the run started from, so the second
// would plan against a state the first is about to change. Steps naming
// disjoint functions do not meet; lambda-deploy always acts on every function.
func validateOneAliasChanger(job Job, add addProblem) {
	var movers []Step
	for _, step := range job.Steps {
		if slices.Contains(LambdaAliasActions, step.Use) && step.Alias != "" {
			movers = append(movers, step)
		}
	}
	for i, later := range movers {
		for _, earlier := range movers[:i] {
			if earlier.Group != later.Group || earlier.Alias != later.Alias || !sameFunctionsMayMeet(earlier, later) || shiftsToDeploy(earlier, later) {
				continue
			}
			add(later.Line, "steps %q and %q both move alias %q of group %q: one step may change an alias in a job, because both would plan against the state before the run", earlier.Name, later.Name, later.Alias, later.Group)
			break
		}
	}
}

// sameFunctionsMayMeet says whether two steps can act on one function.
func sameFunctionsMayMeet(a, b Step) bool {
	if a.Lambda == nil || len(a.Lambda.Functions) == 0 || b.Lambda == nil || len(b.Lambda.Functions) == 0 {
		return true
	}
	return slices.ContainsFunc(a.Lambda.Functions, func(name string) bool { return slices.Contains(b.Lambda.Functions, name) })
}

// shiftsToDeploy says whether one step is a lambda-shift whose target is the
// other (reported by validateShiftTargetStep).
func shiftsToDeploy(a, b Step) bool {
	for _, pair := range [][2]Step{{a, b}, {b, a}} {
		shift, deploy := pair[0], pair[1]
		if shift.Use == ActionLambdaShift && shift.Lambda != nil && shift.Lambda.To != nil && shift.Lambda.To.Step == deploy.Name {
			return true
		}
	}
	return false
}
