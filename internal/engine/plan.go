// Package engine creates and advances runs.
package engine

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// GroupSelection is what a person chose in one group of the job.
type GroupSelection struct {
	Version string
	// Services maps a selected service to its version override; "" means the
	// group's Version. A service that is absent is not selected.
	Services map[string]string
}

// Selection maps a group id to the choice made in that group.
type Selection map[string]GroupSelection

// Built is a run's plan, ready for store.InsertRun.
//
// Legs refer to steps by index: a step leg's StepID points at the position in
// Steps (and in the slice given to store.InsertRun), because step ids do not
// exist until they are inserted. InsertRun translates the index to the id.
type Built struct {
	Steps []store.RunStep
	// Legs holds one "resolve" leg in state queued (StepID nil), then one
	// pending "step" leg per step per selected service of the step's group.
	Legs []store.Leg
	// Resources are the lock resources, sorted and unique.
	Resources []string
	// Accounts maps every AWS account other than the environment's, whose
	// deployment role the run needs, to why (for the "not connected" refusal).
	Accounts map[string]string
}

// Build turns a selection into the steps, legs and lock resources of a run. It
// reports every problem it finds; when there is any, Built is the zero value.
// A step whose group has no selected service is left out, and needs pointing
// at it are removed from the steps that remain.
func Build(job spec.Job, inv spec.Inventory, envName string, sel Selection) (Built, spec.Problems) {
	var problems spec.Problems
	add := func(format string, args ...any) {
		problems = append(problems, spec.Problem{File: job.File, Message: fmt.Sprintf(format, args...)})
	}

	environment, ok := inv.Environment(envName)
	if !ok {
		add("environment %q does not exist", envName)
		return Built{}, problems
	}
	if !slices.Contains(job.Labels, environment.Label) {
		add("environment %q has label %q, which job %q does not allow", envName, environment.Label, job.ID)
		return Built{}, problems
	}

	// selected holds, per group id, its chosen services in group order with their versions.
	type chosen struct{ service, version string }
	selected := map[string][]chosen{}
	total := 0

	groupIDs := make([]string, 0, len(sel))
	for id := range sel {
		groupIDs = append(groupIDs, id)
	}
	sort.Strings(groupIDs)
	for _, groupID := range groupIDs {
		group, ok := job.Group(groupID)
		if !ok {
			add("group %q is not a group of job %q", groupID, job.ID)
			continue
		}
		choice := sel[groupID]
		needsVersion := job.GroupNeedsVersion(groupID)
		if !needsVersion && choice.Version != "" {
			add("group %q takes no version: none of its steps deploys a version", groupID)
			continue
		}
		for _, name := range sortedKeys(choice.Services) {
			if !slices.Contains(group.Services, name) {
				add("service %q is not in group %q", name, groupID)
			}
		}
		for _, name := range group.Services { // group order
			override, isSelected := choice.Services[name]
			if !isSelected {
				continue
			}
			if _, inEnvironment := inv.Services[name].Environments[envName]; !inEnvironment {
				add("service %q does not exist in environment %q", name, envName)
				continue
			}
			version := override
			if version == "" {
				version = choice.Version
			}
			if !needsVersion && version != "" {
				add("group %q takes no version: none of its steps deploys a version", groupID)
				break
			}
			if needsVersion && version == "" {
				add("service %q has no version: set one for the service or for group %q", name, groupID)
				continue
			}
			if version != "" {
				if err := inv.Services[name].Versions.CheckVersion(name, version); err != nil {
					add("%s", err)
					continue
				}
			}
			selected[groupID] = append(selected[groupID], chosen{name, version})
			total++
		}
	}
	if len(problems) == 0 && total == 0 {
		add("no service is selected")
	}
	if len(problems) > 0 {
		return Built{}, problems.Sorted()
	}

	// legServices lists the selected services a step has a leg for: all of its
	// group's, except that ec2-action and asg-action run only for services
	// that have their block in this environment.
	legServices := func(step spec.Step) []string {
		var services []string
		for _, c := range selected[step.Group] {
			if step.AppliesTo(inv.Services[c.service].Environments[envName]) {
				services = append(services, c.service)
			}
		}
		return services
	}
	// Keep the steps that have a leg, in job order.
	kept := map[string]bool{}
	for _, step := range job.Steps {
		if len(legServices(step)) > 0 {
			kept[step.Name] = true
		}
	}
	var built Built
	built.Legs = append(built.Legs, store.Leg{Kind: "resolve", State: "queued"})
	for _, step := range job.Steps {
		if !kept[step.Name] {
			continue
		}
		needs := []spec.Need{}
		for _, need := range step.Needs {
			if kept[need.Step] {
				needs = append(needs, need)
			}
		}
		encoded, err := json.Marshal(needs)
		if err != nil { // a slice of plain structs cannot fail to encode
			panic(fmt.Sprintf("encode needs: %v", err))
		}
		index := int64(len(built.Steps))
		built.Steps = append(built.Steps, store.RunStep{
			Name: step.Name, Use: step.Use, GroupID: step.Group, Position: int(index),
			MaxParallel: step.MaxParallel, Timeout: step.Timeout, Needs: encoded,
		})
		withLeg := legServices(step)
		for _, c := range selected[step.Group] {
			if !slices.Contains(withLeg, c.service) {
				continue
			}
			stepIndex := index
			built.Legs = append(built.Legs, store.Leg{
				StepID: &stepIndex, Kind: "step", Service: c.service, Version: c.version, State: "pending",
			})
		}
	}

	resources := map[string]bool{}
	type writer struct{ step, service string }
	writers := map[string][]writer{} // S3 location -> who writes it
	built.Accounts = map[string]string{}
	needAccount := func(account, why string) {
		if account != "" && account != environment.AWSAccount && built.Accounts[account] == "" {
			built.Accounts[account] = why
		}
	}
	for groupID, chosenServices := range selected {
		for _, c := range chosenServices {
			serviceEnv := inv.Services[c.service].Environments[envName]
			if serviceEnv.ECSService != "" {
				resources[serviceEnv.ECSService] = true
			}
			for _, file := range serviceEnv.EnvFiles {
				resources[file.Destination] = true
			}
			for _, toml := range serviceEnv.Tomls {
				resources[toml.Destination] = true
				needAccount(toml.SourceAccount, fmt.Sprintf("the source account of %s of %s", toml.Name, c.service))
			}
			// Steps that write to S3 lock what they write, and name the
			// accounts whose roles they use.
			values := spec.PlaceholderValues(environment, c.service, serviceEnv.Vars, c.version, "")
			for _, step := range job.Steps {
				if step.Group != groupID {
					continue
				}
				// A step of the tagged actions locks what it selects; the
				// selector, not the instances, because the locks are taken
				// before anything reads AWS.
				switch step.SelectorKind() {
				case "ec2":
					if serviceEnv.HasEC2() {
						resources[serviceEnv.EC2.LockResource("ec2", environment.AWSAccount)] = true
					}
				case "asg":
					if serviceEnv.HasASG() {
						resources[serviceEnv.ASG.LockResource("asg", environment.AWSAccount)] = true
					}
				case "lambda":
					// A deploy changes the function; an invoke changes nothing
					// Yumdrake knows of, so it takes no lock.
					if step.Use == "lambda-deploy" && serviceEnv.HasLambda() {
						resources[serviceEnv.Lambda.LockResource(environment.AWSAccount)] = true
					}
				}
				if !step.AppliesTo(serviceEnv) {
					continue // the step has no leg for this service
				}
				expanded, err := step.Expand(values)
				if err != nil {
					add("step %q for service %q: %v", step.Name, c.service, err)
					continue
				}
				for _, location := range expanded.WrittenS3Locations() {
					resources[location] = true
					writers[location] = append(writers[location], writer{step.Name, c.service})
				}
				for field, account := range expanded.AccountFields() {
					needAccount(account, fmt.Sprintf("%s of step %s", field, step.Name))
				}
			}
		}
	}
	// One location is written once: two writers of it would undo each other
	// (the locks of the run are a set, so this is where they are counted).
	for _, location := range sortedKeys(writers) {
		list := writers[location]
		if len(list) < 2 {
			continue
		}
		stepNames := map[string]bool{}
		for _, w := range list {
			stepNames[w.step] = true
		}
		var names []string
		for _, w := range list {
			if len(stepNames) == len(list) {
				names = append(names, w.step)
			} else {
				names = append(names, w.step+" for "+w.service)
			}
		}
		sort.Strings(names)
		add("the run writes to %s more than once (steps %s): one would overwrite or delete what the other wrote", location, strings.Join(names, ", "))
	}
	// A prefix lock and a lock inside it are different strings within this
	// run; a run that writes both would have one step undo the other. (The
	// locks across runs compare prefixes, see store.AcquireLocks.)
	for _, outer := range sortedKeys(resources) {
		for _, inner := range sortedKeys(resources) {
			if strings.HasPrefix(outer, "s3://") && strings.HasSuffix(outer, "/") && inner != outer && strings.HasPrefix(inner, outer) {
				add("the run writes to %s and also to %s, which lies inside it: one step would overwrite or delete what the other wrote", outer, inner)
			}
		}
	}
	if len(problems) > 0 {
		return Built{}, problems.Sorted()
	}
	built.Resources = sortedKeys(resources)
	return built, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
