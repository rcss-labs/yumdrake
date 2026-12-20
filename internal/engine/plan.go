// Package engine creates and advances runs.
package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// GroupSelection is what a person chose in one group of the job.
type GroupSelection struct {
	Version string
	// ConfigBranch is the branch of the env-config repository the group's env
	// files are read from. Empty means the branch named like the version.
	ConfigBranch string
	// Services maps a selected service to its version override; "" means the
	// group's Version. A service that is absent is not selected.
	Services map[string]string
}

// Selection maps a group id to the choice made in that group.
type Selection map[string]GroupSelection

// oneAtATime says a step runs its legs one batch of one service at a time, so
// services that share a distribution never switch it side by side.
func oneAtATime(step spec.Step) bool {
	return step.Batch != nil && step.Batch.Size == 1
}

// SkippedStep is a step that does not run for some services because its when
// is false there. Reason is the text after "when" in the line shown to people.
type SkippedStep struct {
	Step     string   `json:"step"`
	Services []string `json:"services"`
	Reason   string   `json:"reason"`
}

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
	// Skipped lists the steps whose when is false for some selected services,
	// in job order, services in group order, one entry per step and reason.
	Skipped []SkippedStep
	// StepResources are the lock resources each step takes, by step name.
	StepResources map[string][]string
	// ResourceServices names, for each lock, a service that needs it.
	ResourceServices map[string]string
}

func stepResourcesAdd(set map[string]map[string]bool, step, resource string) {
	if set[step] == nil {
		set[step] = map[string]bool{}
	}
	set[step][resource] = true
}

// Build turns a selection into the steps, legs and lock resources of a run. It
// reports every problem it finds; when there is any, Built is the zero value.
// A step whose group has no selected service is left out, and needs pointing
// at it are removed from the steps that remain.
func Build(job spec.Job, inv spec.Inventory, envName string, sel Selection) (Built, spec.Problems) {
	return BuildWithInputs(job, inv, envName, sel, nil)
}

// BuildWithInputs is Build for a run whose job has inputs: inputs are the final
// values (see spec.Job.CheckInputs). They fill {input.<name>} in every field
// and in every when, so the legs, the locks and the accounts are those of the
// values the person gave. A step that reads an input is checked again once
// filled in, as the files are checked once their placeholders are known.
func BuildWithInputs(job spec.Job, inv spec.Inventory, envName string, sel Selection, inputs map[string]string) (Built, spec.Problems) {
	valuesOf := func(environment spec.Environment, service string, vars map[string]string, version string) map[string]string {
		return spec.PlaceholderValuesWithInputs(environment, service, vars, version, "", inputs)
	}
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
		if choice.ConfigBranch != "" {
			if !needsVersion {
				add("group %q takes no version: its config branch cannot be chosen", groupID)
				continue
			}
			if err := CheckBranchName(choice.ConfigBranch); err != nil {
				add("group %q: config branch %q is not a valid branch name: %s", groupID, choice.ConfigBranch, err)
				continue
			}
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
		if choice.ConfigBranch != "" && len(selected[groupID]) > 0 {
			readsEnvFiles := slices.ContainsFunc(selected[groupID], func(c chosen) bool {
				return len(inv.Services[c.service].Environments[envName].EnvFiles) > 0
			})
			if !readsEnvFiles {
				add("group %q reads no env files in environment %q, so config_branch has nothing to choose", groupID, envName)
			}
		}
	}
	if len(problems) == 0 && total == 0 {
		add("no service is selected")
	}
	if len(problems) > 0 {
		return Built{}, problems.Sorted()
	}

	// legServices lists the selected services a step has a leg for: all of its
	// group's, except that ec2-action, asg-action, rds-action and events-rule run
	// only for services that have their block in this environment, and a step
	// with a when only for services where it holds. Services skipped because of
	// the when are recorded, one entry per step and reason.
	runsFor := func(step spec.Step, c chosen) (bool, error) {
		serviceEnv := inv.Services[c.service].Environments[envName]
		return step.RunsFor(serviceEnv, valuesOf(environment, c.service, serviceEnv.Vars, c.version))
	}
	legs := map[string][]string{}
	var skipped []SkippedStep
	for _, step := range job.AllSteps() {
		var condition spec.Condition
		if step.When != "" {
			var err error
			if condition, err = spec.ParseCondition(step.When); err != nil {
				add("step %q: when: %v", step.Name, err)
				continue
			}
		}
		if singleLegStep(step.Use) {
			// One leg for the run, whatever is selected: the step has no service.
			runs, err := runJobRuns(step, environment, inputs)
			switch {
			case err != nil:
				add("step %q: %v", step.Name, err)
			case runs:
				legs[step.Name] = []string{""}
			case step.When != "":
				reason := condition.Explain(spec.PlaceholderValuesWithInputs(environment, "", nil, "", "", inputs))
				skipped = append(skipped, SkippedStep{Step: step.Name, Reason: reason})
			}
			continue
		}
		var skips []SkippedStep // this step's, one per reason
		for _, c := range selected[step.Group] {
			runs, err := runsFor(step, c)
			if err != nil {
				add("step %q for service %q: %v", step.Name, c.service, err)
				continue
			}
			if runs {
				legs[step.Name] = append(legs[step.Name], c.service)
				continue
			}
			if step.When == "" || !step.AppliesTo(inv.Services[c.service].Environments[envName]) {
				continue // no leg for the block rule, as before: not a skipped step
			}
			serviceEnv := inv.Services[c.service].Environments[envName]
			reason := condition.Explain(valuesOf(environment, c.service, serviceEnv.Vars, c.version))
			index := slices.IndexFunc(skips, func(s SkippedStep) bool { return s.Reason == reason })
			if index < 0 {
				skips = append(skips, SkippedStep{Step: step.Name, Reason: reason})
				index = len(skips) - 1
			}
			skips[index].Services = append(skips[index].Services, c.service)
		}
		skipped = append(skipped, skips...)
	}
	// Keep the steps that have a leg, in job order (the steps of the on_failure,
	// on_success and always blocks come last). Whether anything would run is
	// judged by the ordinary steps: the others run only after them.
	kept := map[string]bool{}
	ordinaryKept := 0
	for _, step := range job.AllSteps() {
		if len(legs[step.Name]) > 0 {
			kept[step.Name] = true
			if step.Phase() == spec.PhaseRun {
				ordinaryKept++
			}
		}
	}
	if len(problems) == 0 && ordinaryKept == 0 && len(skipped) > 0 {
		add("nothing would run: every step is skipped by its when for the selected services in environment %q", envName)
	}
	if len(problems) > 0 {
		return Built{}, problems.Sorted()
	}
	var built Built
	built.Skipped = skipped
	built.Legs = append(built.Legs, store.Leg{Kind: "resolve", State: "queued"})
	for _, step := range job.AllSteps() {
		if !kept[step.Name] {
			continue
		}
		needs := keptNeeds(job, step, kept)
		encoded, err := json.Marshal(needs)
		if err != nil { // a slice of plain structs cannot fail to encode
			panic(fmt.Sprintf("encode needs: %v", err))
		}
		index := int64(len(built.Steps))
		runStep := store.RunStep{
			Name: step.Name, Use: step.Use, GroupID: step.Group, Position: int(index),
			MaxParallel: step.MaxParallel, Timeout: step.Timeout, Needs: encoded, Phase: store.PhaseRun,
		}
		runStep.Phase = step.Phase() // the store's phase names are the spec's
		runStep.AllowFailure = step.AllowFailure
		if step.Retry != nil {
			runStep.RetryAttempts, runStep.RetryWait = step.Retry.Attempts, step.Retry.Wait
		}
		if step.Batch != nil {
			runStep.BatchSize, runStep.BatchWait = step.Batch.Size, step.Batch.Wait
		}
		built.Steps = append(built.Steps, runStep)
		withLeg := legs[step.Name]
		if singleLegStep(step.Use) {
			stepIndex := index
			built.Legs = append(built.Legs, store.Leg{StepID: &stepIndex, Kind: "step", State: "pending"})
			continue
		}
		made := 0 // legs of this step so far: a leg's wave counts only the legs that run
		for _, c := range selected[step.Group] {
			if !slices.Contains(withLeg, c.service) {
				continue
			}
			stepIndex := index
			wave := 0
			if step.Batch != nil {
				wave = made/step.Batch.Size + 1
			}
			made++
			built.Legs = append(built.Legs, store.Leg{
				StepID: &stepIndex, Kind: "step", Service: c.service, Version: c.version, State: "pending", Batch: wave,
			})
		}
	}

	resources := map[string]bool{}
	// stepResources says which steps take each lock: what a run-job step's job
	// takes must be ordered against them (see orderingProblems).
	stepResources := map[string]map[string]bool{}
	resourceService := map[string]string{} // the first service that needs a lock, to name it in a problem
	currentService := ""
	take := func(step, resource string) {
		resources[resource] = true
		if resourceService[resource] == "" {
			resourceService[resource] = currentService
		}
		if stepResources[step] == nil {
			stepResources[step] = map[string]bool{}
		}
		stepResources[step][resource] = true
	}
	takeOwn := func(step, resource string) {
		stepResourcesAdd(stepResources, step, resource)
		if resourceService[resource] == "" {
			resourceService[resource] = currentService
		}
	}
	type writer struct{ step, service string }
	writers := map[string][]writer{} // S3 location -> who writes it
	// The services of each cf-origin step by distribution: legs of one step that
	// share a distribution run side by side unless max_parallel is 1, and each
	// update is guarded by the one version of that configuration.
	type distributionUse struct{ step, lock string }
	distributionServices := map[distributionUse][]string{}
	distributionStep := map[string]spec.Step{}
	// The services of each cf-origin step by distribution and behaviour: one
	// behaviour is switched by one service only, whatever max_parallel says.
	type behaviourUse struct{ step, distribution, behaviour string }
	behaviourServices := map[behaviourUse][]string{}
	// The services of each route53-record step by record: two of them would
	// write the same record twice, so it is refused whatever max_parallel says.
	type recordUse struct{ step, lock string }
	recordServices := map[recordUse][]string{}
	// The services of each terraducktel-apply step by workspace lock: two of
	// them would apply one workspace twice, so it is refused whatever
	// max_parallel says.
	type workspaceUse struct{ step, lock string }
	workspaceServices := map[workspaceUse][]string{}
	helmServices := map[workspaceUse][]string{} // the services that change one helm release in a step
	k8sServices := map[workspaceUse][]string{}  // the services that change one Kubernetes object in a step
	// The services each step takes each k8s lock for, to order the steps that
	// meet in one namespace.
	k8sStepLocks := map[string]map[string]map[string]bool{}
	eksServices := map[workspaceUse][]string{} // the services that change one node group or add-on in a step
	// The steps that apply each workspace lock, and the services they apply it for.
	lockSteps := map[string]map[string]map[string]bool{}
	built.Accounts = map[string]string{}
	needAccount := func(account, why string) {
		if account != "" && account != environment.AWSAccount && built.Accounts[account] == "" {
			built.Accounts[account] = why
		}
	}
	for groupID, chosenServices := range selected {
		for _, c := range chosenServices {
			serviceEnv := inv.Services[c.service].Environments[envName]
			currentService = c.service
			// A step that is skipped for this service uses nothing of it: the
			// ECS service and the config files are taken only for steps that run.
			work := job.ServiceWorkFor(groupID, func(step spec.Step) bool {
				runs, err := runsFor(step, c)
				return err != nil || runs // an error is reported below
			})
			if serviceEnv.ECSService != "" && work.ECS {
				resources[serviceEnv.ECSService] = true
			}
			for _, file := range serviceEnv.EnvFiles {
				if work.Config {
					resources[file.Destination] = true
				}
			}
			for _, toml := range serviceEnv.Tomls {
				if work.Config {
					resources[toml.Destination] = true
					needAccount(toml.SourceAccount, fmt.Sprintf("the source account of %s of %s", toml.Name, c.service))
				}
			}
			// Steps that write to S3 lock what they write, and name the
			// accounts whose roles they use.
			values := valuesOf(environment, c.service, serviceEnv.Vars, c.version)
			for _, step := range job.AllSteps() {
				if step.Group != groupID {
					continue
				}
				// A step skipped for this service does nothing for it.
				if runs, err := step.RunsFor(serviceEnv, values); err != nil || !runs {
					continue // an error was reported above
				}
				own := job.ServiceWorkFor(groupID, func(other spec.Step) bool { return other.Name == step.Name })
				if serviceEnv.ECSService != "" && own.ECS {
					takeOwn(step.Name, serviceEnv.ECSService)
				}
				for _, file := range serviceEnv.EnvFiles {
					if own.Config {
						takeOwn(step.Name, file.Destination)
					}
				}
				for _, toml := range serviceEnv.Tomls {
					if own.Config {
						takeOwn(step.Name, toml.Destination)
					}
				}
				// A step of the tagged actions locks what it selects; the
				// selector, not the instances, because the locks are taken
				// before anything reads AWS.
				switch step.SelectorKind() {
				case "ec2":
					if serviceEnv.HasEC2() {
						take(step.Name, serviceEnv.EC2.LockResource("ec2", environment.AWSAccount))
					}
				case "asg":
					if serviceEnv.HasASG() {
						take(step.Name, serviceEnv.ASG.LockResource("asg", environment.AWSAccount))
					}
				case "rds":
					if serviceEnv.HasRDS() {
						take(step.Name, serviceEnv.RDS.LockResource("rds", environment.AWSAccount))
					}
				case "lambda":
					// A deploy, an alias move and a shift change functions: each
					// takes the lock of every function it acts on (all of the
					// block's, or the step's subset). An invoke and a check
					// change nothing Yumdrake knows of, so they take none.
					if slices.Contains(spec.LambdaAliasActions, step.Use) && serviceEnv.HasLambda() {
						functions, _ := step.LambdaTargets(*serviceEnv.Lambda) // a name the block lacks is refused by ValidateJob and the plan
						for _, function := range functions {
							take(step.Name, serviceEnv.Lambda.LockResourceOf(environment.AWSAccount, function))
						}
					}
				case "events":
					if serviceEnv.HasEvents() {
						take(step.Name, serviceEnv.Events.LockResource("events", environment.AWSAccount))
					}
				}
				expanded, err := step.Expand(values)
				if err != nil {
					add("step %q for service %q: %v", step.Name, c.service, err)
					continue
				}
				// A version that holds "/" (a branch) is checked on every step, since
				// it may reach a field that cannot take it.
				slashVersion := strings.Contains(c.version, "/")
				if slashVersion {
					for _, problem := range step.SlashVersionProblems() {
						add("step %q for service %q: %s", step.Name, c.service, problem)
					}
				}
				if usesInput(step) {
					for _, problem := range step.EmptiedByInputs(values) {
						add("step %q for service %q: %s", step.Name, c.service, problem)
					}
				}
				if slashVersion || usesInput(step) {
					for _, problem := range expanded.CheckExpanded() {
						add("step %q for service %q: %s", step.Name, c.service, problem)
					}
				}
				for _, location := range expanded.WrittenS3Locations() {
					take(step.Name, location)
					writers[location] = append(writers[location], writer{step.Name, c.service})
				}
				for _, lock := range expanded.PromoteLocks(serviceEnv.ECRRepository, c.version) {
					take(step.Name, lock)
				}
				if lock := expanded.DistributionLock(); lock != "" {
					take(step.Name, lock)
					use := distributionUse{step.Name, lock}
					distributionServices[use] = append(distributionServices[use], c.service)
					distributionStep[step.Name] = step
					same := behaviourUse{step.Name, expanded.Distribution, expanded.Behaviour}
					behaviourServices[same] = append(behaviourServices[same], c.service)
				}
				if lock := expanded.RecordLock(environment.AWSAccount); lock != "" {
					take(step.Name, lock)
					use := recordUse{step.Name, lock}
					recordServices[use] = append(recordServices[use], c.service)
				}
				if lock := expanded.HelmLock(environment.AWSAccount); lock != "" {
					take(step.Name, lock)
					use := workspaceUse{step.Name, lock}
					helmServices[use] = append(helmServices[use], c.service)
				}
				if lock := expanded.K8sLock(environment.AWSAccount); lock != "" {
					take(step.Name, lock)
					use := workspaceUse{step.Name, lock}
					k8sServices[use] = append(k8sServices[use], c.service)
					if k8sStepLocks[step.Name] == nil {
						k8sStepLocks[step.Name] = map[string]map[string]bool{}
					}
					if k8sStepLocks[step.Name][lock] == nil {
						k8sStepLocks[step.Name][lock] = map[string]bool{}
					}
					k8sStepLocks[step.Name][lock][c.service] = true
				}
				if lock := expanded.EKSLock(environment.AWSAccount); lock != "" {
					take(step.Name, lock)
					use := workspaceUse{step.Name, lock}
					eksServices[use] = append(eksServices[use], c.service)
				}
				if lock := expanded.TerraDuckTelLock(); lock != "" {
					take(step.Name, lock)
					use := workspaceUse{step.Name, lock}
					workspaceServices[use] = append(workspaceServices[use], c.service)
					if lockSteps[lock] == nil {
						lockSteps[lock] = map[string]map[string]bool{}
					}
					if lockSteps[lock][step.Name] == nil {
						lockSteps[lock][step.Name] = map[string]bool{}
					}
					lockSteps[lock][step.Name][c.service] = true
				}
				for field, account := range expanded.AccountFields() {
					needAccount(account, fmt.Sprintf("%s of step %s", field, step.Name))
				}
			}
		}
	}
	for use, services := range behaviourServices {
		if len(services) < 2 {
			continue
		}
		sort.Strings(services)
		quoted := make([]string, len(services))
		for i, name := range services {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		add("services %s both switch behaviour %q of distribution %s in step %q: one behaviour can be switched by one service only",
			strings.Join(quoted[:len(quoted)-1], ", ")+" and "+quoted[len(quoted)-1], use.behaviour, use.distribution, use.step)
	}
	for use, services := range recordServices {
		if len(services) < 2 {
			continue
		}
		sort.Strings(services)
		quoted := make([]string, len(services))
		for i, name := range services {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		add("services %s and %s change the same record in step %q",
			strings.Join(quoted[:len(quoted)-1], ", "), quoted[len(quoted)-1], use.step)
	}
	for use, services := range workspaceServices {
		if len(services) < 2 {
			continue
		}
		sort.Strings(services)
		quoted := make([]string, len(services))
		for i, name := range services {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		add("services %s and %s apply the same workspace in step %q: one workspace takes one apply at a time",
			strings.Join(quoted[:len(quoted)-1], ", "), quoted[len(quoted)-1], use.step)
	}
	for use, services := range helmServices {
		if len(services) < 2 {
			continue
		}
		sort.Strings(services)
		quoted := make([]string, len(services))
		for i, name := range services {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		add("services %s and %s change the same release in step %q: one release takes one change at a time",
			strings.Join(quoted[:len(quoted)-1], ", "), quoted[len(quoted)-1], use.step)
	}
	for use, services := range k8sServices {
		if len(services) < 2 {
			continue
		}
		sort.Strings(services)
		quoted := make([]string, len(services))
		for i, name := range services {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		add("services %s and %s change the same Kubernetes object in step %q: one object takes one change at a time",
			strings.Join(quoted[:len(quoted)-1], ", "), quoted[len(quoted)-1], use.step)
	}
	// A namespace lock ends with "/" and covers every k8s lock of the
	// namespace; the store makes runs wait for each other, but the locks of
	// one run never conflict, so the steps that meet in a namespace must be
	// ordered by needs.
	k8sStepNames := sortedKeys(k8sStepLocks)
	for i, first := range k8sStepNames {
		for _, second := range k8sStepNames[i+1:] {
			if lock, clash := k8sNamespaceClash(k8sStepLocks[first], k8sStepLocks[second]); clash {
				firstServices, secondServices := map[string]bool{}, map[string]bool{}
				for _, services := range k8sStepLocks[first] {
					maps.Copy(firstServices, services)
				}
				for _, services := range k8sStepLocks[second] {
					maps.Copy(secondServices, services)
				}
				if !applyStepsOrdered(job, first, second, firstServices, secondServices) {
					add("steps %q and %q change the same Kubernetes namespace (%s): one must need the other", first, second, lock)
				}
			}
		}
	}
	for use, services := range eksServices {
		if len(services) < 2 {
			continue
		}
		sort.Strings(services)
		quoted := make([]string, len(services))
		for i, name := range services {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		noun := "node group"
		if strings.Contains(use.lock, ":addon/") {
			noun = "add-on"
		}
		add("services %s and %s change the same %s in step %q: one %s takes one change at a time",
			strings.Join(quoted[:len(quoted)-1], ", "), quoted[len(quoted)-1], noun, use.step, noun)
	}
	for _, lock := range sortedKeys(lockSteps) {
		names := sortedKeys(lockSteps[lock])
		for i, first := range names {
			for _, second := range names[i+1:] {
				if !applyStepsOrdered(job, first, second, lockSteps[lock][first], lockSteps[lock][second]) {
					add("steps %q and %q apply the same workspace (%s): one must need the other, so that one workspace takes one apply at a time", first, second, lock)
				}
			}
		}
	}
	for use, services := range distributionServices {
		if len(services) < 2 || distributionStep[use.step].MaxParallel == 1 || oneAtATime(distributionStep[use.step]) {
			continue
		}
		sort.Strings(services)
		quoted := make([]string, len(services))
		for i, name := range services {
			quoted[i] = fmt.Sprintf("%q", name)
		}
		list := quoted[0]
		if len(quoted) > 1 {
			list = strings.Join(quoted[:len(quoted)-1], ", ") + " and " + quoted[len(quoted)-1]
		}
		add("services %s use the same distribution in step %q: set max_parallel: 1 or batch size 1 so they switch one after the other", list, use.step)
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
	built.ResourceServices = resourceService
	built.StepResources = map[string][]string{}
	for name, set := range stepResources {
		built.StepResources[name] = sortedKeys(set)
	}
	return built, nil
}

// k8sNamespaceClash finds a namespace prefix lock (ending with "/") taken by
// one step that the other step's locks fall under, the same prefix included.
func k8sNamespaceClash(first, second map[string]map[string]bool) (string, bool) {
	for _, pair := range [][2]map[string]map[string]bool{{first, second}, {second, first}} {
		for _, outer := range sortedKeys(pair[0]) {
			if !strings.HasSuffix(outer, "/") {
				continue
			}
			for _, inner := range sortedKeys(pair[1]) {
				if strings.HasPrefix(inner, outer) {
					return outer, true
				}
			}
		}
	}
	return "", false
}

// applyStepsOrdered says whether one of two steps runs after the other for
// every service they share a workspace on: one needs the other, directly or
// through other steps. A per-service need orders the two steps only for the
// same service, so it counts only when both steps apply for that one service.
func applyStepsOrdered(job spec.Job, first, second string, firstServices, secondServices map[string]bool) bool {
	byName := map[string]spec.Step{}
	for _, step := range job.AllSteps() {
		byName[step.Name] = step
	}
	// reaches follows needs from one step to another, over step-scope edges
	// only unless anyScope.
	reaches := func(from, to string, anyScope bool) bool {
		visited := map[string]bool{}
		var walk func(name string) bool
		walk = func(name string) bool {
			for _, need := range byName[name].Needs {
				if !anyScope && need.Scope == "service" {
					continue
				}
				if need.Step == to {
					return true
				}
				if !visited[need.Step] {
					visited[need.Step] = true
					if walk(need.Step) {
						return true
					}
				}
			}
			return false
		}
		return walk(from)
	}
	if reaches(first, second, false) || reaches(second, first, false) {
		return true
	}
	if len(firstServices) == 1 && len(secondServices) == 1 && maps.Equal(firstServices, secondServices) {
		return reaches(first, second, true) || reaches(second, first, true)
	}
	return false
}

// keptNeeds lists the needs of a kept step among the kept steps. A need on a
// step the run leaves out is replaced by what that step needed, transitively,
// so the ordering that went through it is not lost. An inherited need is per
// service only when every edge on the way is; otherwise it is for the whole
// step. A step reached more than one way is listed once, with the strongest
// scope, and a step is never its own need.
func keptNeeds(job spec.Job, step spec.Step, kept map[string]bool) []spec.Need {
	byName := make(map[string]spec.Step, len(job.Steps))
	for _, s := range job.AllSteps() {
		byName[s.Name] = s
	}
	out := []spec.Need{}
	index := map[string]int{}
	visited := map[string]bool{}
	// perService says that every edge from the step down to needs is per service.
	var walk func(needs []spec.Need, perService, direct bool)
	walk = func(needs []spec.Need, perService, direct bool) {
		for _, need := range needs {
			if need.Step == step.Name {
				continue
			}
			edgeService := perService && need.Scope == "service"
			if kept[need.Step] {
				inherited := need
				if !direct {
					inherited.Scope = "step"
					if edgeService {
						inherited.Scope = "service"
					}
				}
				if i, seen := index[need.Step]; seen {
					if inherited.Scope != "service" {
						out[i].Scope = inherited.Scope
					}
					continue
				}
				index[need.Step] = len(out)
				out = append(out, inherited)
				continue
			}
			key := fmt.Sprintf("%s/%t", need.Step, edgeService)
			if visited[key] {
				continue
			}
			visited[key] = true
			walk(byName[need.Step].Needs, edgeService, false)
		}
	}
	walk(step.Needs, true, true)
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// usesInput says whether a step writes an input in a field or in its when.
func usesInput(step spec.Step) bool {
	for _, name := range append(step.Placeholders(), whenNames(step)...) {
		if _, ok := spec.InputNameOf(name); ok {
			return true
		}
	}
	return false
}

func whenNames(step spec.Step) []string {
	if step.When == "" {
		return nil
	}
	condition, err := spec.ParseCondition(step.When)
	if err != nil {
		return nil
	}
	return condition.Names()
}

// mergeResources is the sorted union of two lock lists.
func mergeResources(a, b []string) []string {
	set := map[string]bool{}
	for _, list := range [][]string{a, b} {
		for _, resource := range list {
			set[resource] = true
		}
	}
	return sortedKeys(set)
}

// CheckBranchName reports why name cannot be a git branch name, following
// git check-ref-format; nil when it can.
func CheckBranchName(name string) error {
	switch {
	case name == "@":
		return errors.New("it cannot be the single character @")
	case strings.HasPrefix(name, "-"):
		return errors.New("it cannot start with a dash")
	case strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/"):
		return errors.New("it cannot start or end with a slash")
	case strings.HasSuffix(name, "."):
		return errors.New("it cannot end with a dot")
	case strings.Contains(name, ".."), strings.Contains(name, "//"), strings.Contains(name, "@{"):
		return errors.New("it cannot contain .., // or @{")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(" ~^:?*[\\", r) {
			return errors.New("it contains a character git does not allow in a branch name")
		}
	}
	for _, part := range strings.Split(name, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return errors.New("no part between slashes can start with a dot or end with .lock")
		}
	}
	return nil
}
