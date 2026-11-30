package spec

import (
	"fmt"
	"sort"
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
					writes = append(writes, target.WorkspaceWrites()...)
				}
			}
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
			}
		}
	}
}
