package spec

import (
	"fmt"
	"sort"
	"strings"
)

// PlaceholderValues are the values of every placeholder for one service in one
// environment of a run: the built-ins and the service's vars for that
// environment. version is "" for a version-less group; a step that writes
// {version} then fails to fill in, but a group with such a step needs a version.
func PlaceholderValues(environment Environment, service string, vars map[string]string, version, run string) map[string]string {
	values := make(map[string]string, len(vars)+len(builtinPlaceholders))
	for name, value := range vars {
		values[name] = value
	}
	// Built-ins last: a var can never shadow one (the parser refuses the name).
	values["env"] = environment.Name
	values["label"] = environment.Label
	values["service"] = service
	values["version"] = version
	values["account"] = environment.AWSAccount
	values["run"] = run
	return values
}

// accountIDs returns the set of accounts listed in accounts.yaml.
func (inv Inventory) accountIDs() map[string]bool {
	accounts := map[string]bool{}
	for _, environment := range inv.Environments {
		accounts[environment.AWSAccount] = true
	}
	return accounts
}

// validateStepsAgainstInventory applies the checks of the step fields that need
// the inventory: for every environment the job's labels allow and every service
// of the step's group that exists there, the step needs ECS fields when it acts
// on an ECS service, its placeholders must fill in, and the filled-in text must
// be well formed and name only accounts of accounts.yaml.
func validateStepsAgainstInventory(job Job, inv Inventory, add addProblem) {
	var permitted []Environment
	for _, environment := range inv.Environments {
		if contains(job.Labels, environment.Label) {
			permitted = append(permitted, environment)
		}
	}
	accounts := inv.accountIDs()
	reported := map[string]bool{}
	report := func(line int, format string, args ...any) {
		message := fmt.Sprintf(format, args...)
		if !reported[message] {
			reported[message] = true
			add(line, "%s", message)
		}
	}

	foreign := map[string]*foreignChangeProblem{}
	defer reportForeignChanges(foreign, job, add)

	for _, step := range job.Steps {
		if _, err := step.ChangeClass(); err != nil && step.Use != "" { // a step with no action was reported by the parser
			report(step.Line, "step %q: %v", step.Name, err)
		}
	}

	for _, step := range job.Steps {
		group, ok := job.Group(step.Group)
		if !ok {
			continue // reported by validateSteps
		}
		for _, environment := range permitted {
			for _, name := range group.Services {
				service, known := inv.Services[name]
				if !known {
					continue
				}
				block, inEnvironment := service.Environments[environment.Name]
				if !inEnvironment {
					continue
				}
				if step.NeedsECS() && !block.HasECS() {
					if step.Use == "verify" {
						report(step.Line, "step %q (verify) needs an ECS service or a url, but service %q has no ecs_service in environment %q", step.Name, name, environment.Name)
					} else {
						report(step.Line, "step %q uses %s, but service %q has no ecs_service in environment %q", step.Name, step.Use, name, environment.Name)
					}
				}
				values := PlaceholderValues(environment, name, block.Vars, "1.0.0", "1")
				expanded, err := step.Expand(values)
				if err != nil {
					report(step.Line, "step %q, service %q in environment %q: %v", step.Name, name, environment.Name, err)
					continue
				}
				for _, problem := range expanded.CheckExpanded() {
					report(step.Line, "step %q, service %q in environment %q: %s", step.Name, name, environment.Name, problem)
				}
				validateForeignChange(foreign, job, inv, step, expanded, environment)
				fields := expanded.AccountFields()
				names := make([]string, 0, len(fields))
				for field := range fields {
					names = append(names, field)
				}
				sort.Strings(names)
				for _, field := range names {
					if account := fields[field]; awsAccountPattern.MatchString(account) && !accounts[account] {
						report(step.Line, "step %q, service %q in environment %q: %s %q is not an account in accounts.yaml", step.Name, name, environment.Name, field, account)
					}
				}
			}
		}
	}
}

// validateWorkspaceReads refuses a step that reads a workspace path when no
// step it needs, directly or through others, writes that path. Workspaces are
// per service, and a service belongs to one group, so only steps of the same
// group count as writers.
func validateWorkspaceReads(job Job, add addProblem) {
	steps := map[string]Step{}
	for _, step := range job.Steps {
		if _, dup := steps[step.Name]; !dup {
			steps[step.Name] = step
		}
	}
	for _, step := range job.Steps {
		reads := step.WorkspaceReads()
		if len(reads) == 0 {
			continue
		}
		var writes []string
		for _, target := range neededSameGroup(steps, step) {
			writes = append(writes, target.WorkspaceWrites()...)
		}
		for _, read := range reads {
			covered := false
			for _, written := range writes {
				if WorkspaceCovers(written, read) || (step.Use == "run-code" && WorkspaceUnder(written, read)) {
					covered = true
					break
				}
			}
			if !covered {
				add(step.Line, "step %q reads %q from the workspace, but no step it needs writes that path (a step writes with s3-action get or run-code keep, and must be listed in needs, directly or through other steps)", step.Name, read)
				continue
			}
			var writers []Step
			for _, target := range neededSameGroup(steps, step) {
				for _, written := range target.WorkspaceWrites() {
					if WorkspaceCovers(written, read) {
						writers = append(writers, target)
						break
					}
				}
			}
			if last := lastWriters(steps, writers); len(last) > 1 {
				names := make([]string, len(last))
				for i, writer := range last {
					names[i] = fmt.Sprintf("%q", writer.Name)
				}
				sort.Strings(names)
				add(step.Line, "step %q reads %q from the workspace, but steps %s both write it and neither waits for the other; make one need the other", step.Name, read, strings.Join(names, " and "))
			}
		}
	}
}

// neededSameGroup lists the steps of step's group that it needs, directly or
// through other steps (any group on the way), nearest first.
func neededSameGroup(steps map[string]Step, step Step) []Step {
	var found []Step
	seen := map[string]bool{step.Name: true}
	queue := []string{step.Name}
	for len(queue) > 0 {
		current := steps[queue[0]]
		queue = queue[1:]
		for _, need := range current.Needs {
			target, exists := steps[need.Step]
			if !exists || seen[need.Step] {
				continue
			}
			seen[need.Step] = true
			queue = append(queue, need.Step)
			if target.Group == step.Group {
				found = append(found, target)
			}
		}
	}
	return found
}

// WorkspaceProducer finds the step that wrote the workspace path read by the
// named step: a step of the same group it needs, directly or through others,
// that writes exactly path (run-code keep, s3-action get to). When several
// write it, the one that runs last is meant: a candidate another candidate
// needs is an earlier write. ok is false when no step, or no single last
// step, can be named.
func (j Job) WorkspaceProducer(reader, path string) (producer Step, ok bool) {
	candidates, steps := j.workspaceWriters(reader, path)
	last := lastWriters(steps, candidates)
	if len(last) != 1 {
		return Step{}, false
	}
	return last[0], true
}

// lastWriters keeps the candidates no other candidate needs: the writes that
// are not followed by another. More than one means two writers nothing orders.
func lastWriters(steps map[string]Step, candidates []Step) []Step {
	var last []Step
	for _, candidate := range candidates {
		earlier := false
		for _, other := range candidates {
			if other.Name == candidate.Name {
				continue
			}
			for _, needed := range neededSameGroup(steps, other) {
				if needed.Name == candidate.Name {
					earlier = true
				}
			}
		}
		if !earlier {
			last = append(last, candidate)
		}
	}
	return last
}

// WorkspaceWriters lists the steps of the same group that the named step needs,
// directly or through others, and that write exactly path. An empty list means
// no step the reader waits for made that entry (a step it does not need, such
// as a parallel one, may have).
func (j Job) WorkspaceWriters(reader, path string) []Step {
	writers, _ := j.workspaceWriters(reader, path)
	return writers
}

func (j Job) workspaceWriters(reader, path string) ([]Step, map[string]Step) {
	steps := map[string]Step{}
	for _, step := range j.Steps {
		if _, dup := steps[step.Name]; !dup {
			steps[step.Name] = step
		}
	}
	start, exists := steps[reader]
	if !exists {
		return nil, steps
	}
	var candidates []Step
	for _, target := range neededSameGroup(steps, start) {
		for _, written := range target.WorkspaceWrites() {
			if WorkspaceCovers(written, path) {
				candidates = append(candidates, target)
				break
			}
		}
	}
	return candidates, steps
}
