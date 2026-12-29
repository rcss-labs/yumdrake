package spec

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// PlaceholderValues are the values of every placeholder for one service in one
// environment of a run: the built-ins and the service's vars for that
// environment. version is "" for a version-less group; a step that writes
// {version} then fails to fill in, but a group with such a step needs a version.
func PlaceholderValues(environment Environment, service string, vars map[string]string, version, run string) map[string]string {
	return PlaceholderValuesWithInputs(environment, service, vars, version, run, nil)
}

// PlaceholderValuesWithInputs is PlaceholderValues plus the values of the job's
// inputs, which fill {input.<name>}.
func PlaceholderValuesWithInputs(environment Environment, service string, vars map[string]string, version, run string, inputs map[string]string) map[string]string {
	values := make(map[string]string, len(vars)+len(builtinPlaceholders)+len(inputs))
	for name, value := range inputs {
		values[InputPlaceholder(name)] = value
	}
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

// accountIDs returns the set of accounts listed in accounts.yaml, read-only ones included.
func (inv Inventory) accountIDs() map[string]bool {
	accounts := map[string]bool{}
	for _, account := range inv.ReadOnlyAccounts {
		accounts[account] = true
	}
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
	samples := job.SampleInputs()
	check := newForeignCheck(job, inv, accounts)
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

	for _, step := range job.AllSteps() {
		if _, err := step.ChangeClass(); err != nil && step.Use != "" { // a step with no action was reported by the parser
			report(step.Line, "step %q: %v", step.Name, err)
		}
	}

	for _, step := range job.AllSteps() {
		group, ok := job.Group(step.Group)
		if !ok {
			continue // reported by validateSteps
		}
		if kind := step.SelectorKind(); kind != "" && !groupHasBlock(group, permitted, inv, step) {
			if kind == "logs" {
				report(step.Line, "step %q uses log-check, but no service of group %q has a logs block or an ECS service in an environment the job may run in", step.Name, group.ID)
			} else {
				uses := step.Use
				if kind == "health" {
					uses = "verify with health"
				}
				report(step.Line, "step %q uses %s, but no service of group %q has %s block in an environment the job may run in", step.Name, uses, group.ID, withArticle(kind))
			}
		}
		memo := newStepMemo(step)
		skipped, runs, failed := 0, 0, false // service and environment pairs where when is false, where the step runs, and whether when could not be evaluated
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
				values := PlaceholderValuesWithInputs(environment, name, block.Vars, "1.0.0", "1", samples)
				runsHere, err := step.maybeRunsFor(block, values)
				if err != nil {
					if step.AppliesTo(block) {
						failed = true
						report(step.Line, "step %q, service %q in environment %q: %v", step.Name, name, environment.Name, err)
					}
					continue
				}
				if !runsHere {
					if step.AppliesTo(block) {
						skipped++ // its when is false here: none of the checks below apply
					}
					continue // the step runs only for services with its block, and where its when holds
				}
				runs++
				if block.Lambda != nil && step.SelectorKind() == "lambda" {
					for _, problem := range step.lambdaFunctionProblems(*block.Lambda, name, environment.Name) {
						report(step.Line, "%s", problem)
					}
				}
				if step.RunIn != "" {
					if _, found := inv.RunLocation(environment.AWSAccount, step.RunIn); !found {
						report(step.Line, "step %q runs in %q, but account %s (environment %q) has no run location %q", step.Name, step.RunIn, environment.AWSAccount, environment.Name, step.RunIn)
					}
				}
				if step.NeedsECS() && !block.HasECS() {
					if step.Use == "verify" {
						report(step.Line, "step %q (verify) needs an ECS service or a url, but service %q has no ecs_service in environment %q", step.Name, name, environment.Name)
					} else {
						report(step.Line, "step %q uses %s, but service %q has no ecs_service in environment %q", step.Name, step.Use, name, environment.Name)
					}
				}
				if step.Use == "ecr-promote" {
					if block.ECRRepository == "" {
						report(step.Line, "step %q uses ecr-promote, but service %q has no ecr_repository in environment %q", step.Name, name, environment.Name)
						continue
					}
					if expanded, err := step.Expand(values); err == nil {
						if problem := expanded.PromoteProblem(environment.AWSAccount, block.ECRRepository); problem != "" {
							report(step.Line, "step %q, service %q in environment %q: %s", step.Name, name, environment.Name, problem)
						}
					}
				}
				var result stepEvaluation
				if step.Health {
					// The address comes from this service's block, so the result is
					// not shared with other services; the block's address gets the
					// checks of a url written on the step.
					result = evaluateStep(step.WithHealth(block.Health), nil, values, foreign, check, environment, accounts)
				} else {
					result = memo.get(environment, values, func() stepEvaluation {
						return evaluateStep(step, memo.templates, values, foreign, check, environment, accounts)
					})
				}
				if result.expandErr != "" {
					report(step.Line, "step %q, service %q in environment %q: %s", step.Name, name, environment.Name, result.expandErr)
					continue
				}
				for _, problem := range result.problems {
					report(step.Line, "step %q, service %q in environment %q: %s", step.Name, name, environment.Name, problem)
				}
				for _, unknown := range result.unknownAccounts {
					report(step.Line, "step %q, service %q in environment %q: %s %q is not an account in accounts.yaml", step.Name, name, environment.Name, unknown.field, unknown.account)
				}
			}
		}
		if step.When != "" && runs == 0 && skipped > 0 && !failed {
			report(step.Line, "step %q never runs: its when is false for every service of group %q in every environment the job may run in", step.Name, group.ID)
		}
	}
}

// withArticle puts "a" or "an" before the name of a service block.
func withArticle(kind string) string {
	if kind == "lambda" || kind == "health" {
		return "a " + kind
	}
	return "an " + kind
}

// groupHasBlock says whether some service of the group has the block the step's
// action looks resources up in, in an environment the job may run in.
func groupHasBlock(group Group, permitted []Environment, inv Inventory, step Step) bool {
	for _, name := range group.Services {
		service, known := inv.Services[name]
		if !known {
			return true // reported on its own
		}
		for _, environment := range permitted {
			if block, ok := service.Environments[environment.Name]; ok && step.AppliesTo(block) {
				return true
			}
		}
	}
	return false
}

// onStepEvaluation is a test hook called once for every step evaluation that
// is actually computed (not served from the memo).
var onStepEvaluation func()

type unknownAccount struct{ field, account string }

// stepEvaluation is what a step comes to once its placeholders are filled in
// for one service of one environment, without the service and environment
// names, so that legs with the same values share it.
type stepEvaluation struct {
	expandErr       string
	problems        []string
	unknownAccounts []unknownAccount
}

func evaluateStep(step Step, templates *templateCache, values map[string]string, foreign map[string]*foreignChangeProblem, check *foreignCheck, environment Environment, accounts map[string]bool) stepEvaluation {
	if onStepEvaluation != nil {
		onStepEvaluation()
	}
	expanded, err := step.expandWith(templates, values)
	if err != nil {
		return stepEvaluation{expandErr: err.Error()}
	}
	result := stepEvaluation{problems: expanded.CheckExpanded()}
	validateForeignChange(foreign, check, step, expanded, environment)
	var buffer [3]accountField
	for _, field := range expanded.appendAccountFields(buffer[:0]) {
		if awsAccountPattern.MatchString(field.account) && !accounts[field.account] {
			result.unknownAccounts = append(result.unknownAccounts, unknownAccount{field.name, field.account})
		}
	}
	return result
}

// stepMemo remembers evaluations of one step. The result depends on the
// environment (its account decides what is foreign) and on the values of the
// placeholders the step's fields write, so legs that agree on both share one
// evaluation. A step whose placeholders cannot be listed is never remembered.
type stepMemo struct {
	names      []string
	listable   bool
	perService bool
	templates  *templateCache
	done       map[string]stepEvaluation
}

func newStepMemo(step Step) *stepMemo {
	memo := &stepMemo{listable: true, templates: newTemplateCache(), done: map[string]stepEvaluation{}}
	seen := map[string]bool{}
	for _, field := range step.templateFields() {
		names, err := field.names()
		if err != nil {
			memo.listable = false
			return memo
		}
		for _, name := range names {
			if !seen[name] {
				seen[name] = true
				memo.names = append(memo.names, name)
			}
		}
	}
	sort.Strings(memo.names)
	memo.perService = slices.Contains(memo.names, "service")
	return memo
}

func (m *stepMemo) get(environment Environment, values map[string]string, compute func() stepEvaluation) stepEvaluation {
	if !m.listable || m.perService {
		return compute()
	}
	var key strings.Builder
	key.WriteString(environment.Name)
	for _, name := range m.names {
		value := values[name]
		key.WriteByte(0)
		key.WriteString(strconv.Itoa(len(value)))
		key.WriteByte(':')
		key.WriteString(value)
	}
	if found, ok := m.done[key.String()]; ok {
		return found
	}
	result := compute()
	m.done[key.String()] = result
	return result
}

// validateWorkspaceReads refuses a step that reads a workspace path when no
// step it needs, directly or through others, writes that path. Workspaces are
// per service, and a service belongs to one group, so only steps of the same
// group count as writers.
func validateWorkspaceReads(job Job, add addProblem) {
	graph := newStepGraph(job.AllSteps())
	for _, step := range job.AllSteps() {
		reads := step.WorkspaceReads()
		if len(reads) == 0 {
			continue
		}
		needed := graph.neededSameGroup(step)
		var writes []string
		for _, target := range needed {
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
			for _, target := range needed {
				if !target.AllowFailure {
					continue
				}
				for _, written := range target.WorkspaceWrites() {
					if WorkspaceCovers(written, read) || (step.Use == "run-code" && WorkspaceUnder(written, read)) {
						add(step.Line, "%s", readsAllowedMessage(step.Name, target.Name))
						break
					}
				}
			}
			writers := writersOf(needed, read)
			if last := graph.lastWriters(writers); len(last) > 1 && !anyHasWhen(last) {
				// With a when on a writer, validateWorkspaceWritersRun decides: two
				// writers that never run for the same service need no order.
				add(step.Line, "%s", unorderedWritersMessage(step.Name, read, last))
			}
		}
	}
}

// validateWorkspaceWritersRun refuses a step that reads a workspace path when,
// for some service and environment where the reader runs, every step it needs
// that writes the path is skipped by its when. validateWorkspaceReads has
// already refused a path nothing writes at all.
func validateWorkspaceWritersRun(job Job, inv Inventory, add addProblem) {
	samples := job.SampleInputs()
	hasWhen := false
	for _, step := range job.AllSteps() {
		hasWhen = hasWhen || step.When != ""
	}
	if !hasWhen {
		return
	}
	graph := newStepGraph(job.AllSteps())
	reported := map[string]bool{}
	for _, reader := range job.AllSteps() {
		reads := reader.WorkspaceReads()
		group, ok := job.Group(reader.Group)
		if len(reads) == 0 || !ok {
			continue
		}
		needed := graph.neededSameGroup(reader)
		for _, environment := range inv.Environments {
			if !contains(job.Labels, environment.Label) {
				continue
			}
			for _, name := range group.Services {
				block, inEnvironment := inv.Services[name].Environments[environment.Name]
				values := PlaceholderValuesWithInputs(environment, name, block.Vars, "1.0.0", "1", samples)
				if runs, err := reader.maybeRunsFor(block, values); !inEnvironment || err != nil || !runs {
					continue
				}
				for _, read := range reads {
					var writers []Step
					for _, writer := range needed {
						for _, written := range writer.WorkspaceWrites() {
							if WorkspaceCovers(written, read) || (reader.Use == "run-code" && WorkspaceUnder(written, read)) {
								writers = append(writers, writer)
								break
							}
						}
					}
					if len(writers) == 0 {
						continue // reported by validateWorkspaceReads
					}
					var running []Step
					for _, writer := range writers {
						if runs, err := writer.maybeRunsFor(block, values); err != nil || runs {
							running = append(running, writer)
						}
					}
					if last := graph.lastWriters(running); len(last) > 1 && anyHasWhen(last) {
						if message := unorderedWritersMessage(reader.Name, read, last); !reported[message] {
							reported[message] = true
							add(reader.Line, "%s", message)
						}
					}
					var names []string
					for _, writer := range writers {
						if runs, err := writer.maybeRunsFor(block, values); err != nil || runs {
							names = nil
							break
						}
						names = append(names, fmt.Sprintf("%q", writer.Name))
					}
					if len(names) == 0 {
						continue
					}
					message := fmt.Sprintf("step %q reads %q from the workspace, but step %s, which writes it, is skipped by its when for service %q in environment %q", reader.Name, read, names[0], name, environment.Name)
					if len(names) > 1 {
						message = fmt.Sprintf("step %q reads %q from the workspace, but steps %s, which write it, are skipped by their when for service %q in environment %q", reader.Name, read, strings.Join(names, " and "), name, environment.Name)
					}
					if !reported[message] {
						reported[message] = true
						add(reader.Line, "%s", message)
					}
				}
			}
		}
	}
}

// readsAllowedMessage refuses a step that reads what a step allowed to fail
// writes: a failed writer leaves nothing to read.
func readsAllowedMessage(reader, writer string) string {
	return fmt.Sprintf("step %q reads what step %q writes, and %q may fail (allow_failure: true), so what it writes may not be there", reader, writer, writer)
}

func anyHasWhen(steps []Step) bool {
	for _, step := range steps {
		if step.When != "" {
			return true
		}
	}
	return false
}

func unorderedWritersMessage(reader, read string, last []Step) string {
	return fmt.Sprintf("step %q reads %q from the workspace, but steps %s both write it and neither waits for the other; make one need the other", reader, read, QuotedStepNames(last))
}

// QuotedStepNames is the steps' names for a message, in order: "a" and "b".
func QuotedStepNames(steps []Step) string {
	names := make([]string, len(steps))
	for i, step := range steps {
		names[i] = fmt.Sprintf("%q", step.Name)
	}
	sort.Strings(names)
	return strings.Join(names, " and ")
}

// writersOf keeps the steps that write exactly path (or a path that covers it).
func writersOf(steps []Step, path string) []Step {
	var writers []Step
	for _, target := range steps {
		for _, written := range target.WorkspaceWrites() {
			if WorkspaceCovers(written, path) {
				writers = append(writers, target)
				break
			}
		}
	}
	return writers
}

// stepGraph answers "which steps does this step need, directly or through
// others" once per step. The needs may be cyclic or name unknown steps (the
// validation that reports those can run after this one), so the search keeps a
// visited set and never follows an unknown name.
type stepGraph struct {
	steps     map[string]Step // by name; with duplicate names the first wins
	reachable map[string][]string
	reachSet  map[string]map[string]bool
}

func newStepGraph(list []Step) *stepGraph {
	graph := &stepGraph{
		steps:     make(map[string]Step, len(list)),
		reachable: map[string][]string{},
		reachSet:  map[string]map[string]bool{},
	}
	for _, step := range list {
		if _, dup := graph.steps[step.Name]; !dup {
			graph.steps[step.Name] = step
		}
	}
	return graph
}

// reach lists the names of the steps named step needs, directly or through
// others, nearest first (breadth first, in the order of the needs), never the
// step itself. The answer is computed once per name.
func (g *stepGraph) reach(name string) []string {
	if found, done := g.reachable[name]; done {
		return found
	}
	var found []string
	seen := map[string]bool{name: true}
	queue := []string{name}
	for len(queue) > 0 {
		current := g.steps[queue[0]]
		queue = queue[1:]
		for _, need := range current.Needs {
			if _, exists := g.steps[need.Step]; !exists || seen[need.Step] {
				continue
			}
			seen[need.Step] = true
			queue = append(queue, need.Step)
			found = append(found, need.Step)
		}
	}
	set := make(map[string]bool, len(found))
	for _, n := range found {
		set[n] = true
	}
	g.reachable[name] = found
	g.reachSet[name] = set
	return found
}

// neededSameGroup lists the steps of step's group that it needs, directly or
// through other steps (any group on the way), nearest first.
func (g *stepGraph) neededSameGroup(step Step) []Step {
	var found []Step
	for _, name := range g.reach(step.Name) {
		if target := g.steps[name]; target.Group == step.Group {
			found = append(found, target)
		}
	}
	return found
}

// needsSameGroup reports whether other needs the step named name, directly or
// through others, with that step in other's group.
func (g *stepGraph) needsSameGroup(other Step, name string) bool {
	g.reach(other.Name)
	return g.reachSet[other.Name][name] && g.steps[name].Group == other.Group
}

// lastWriters keeps the candidates no other candidate needs: the writes that
// are not followed by another. More than one means two writers nothing orders.
func (g *stepGraph) lastWriters(candidates []Step) []Step {
	var last []Step
	for _, candidate := range candidates {
		earlier := false
		for _, other := range candidates {
			if other.Name != candidate.Name && g.needsSameGroup(other, candidate.Name) {
				earlier = true
				break
			}
		}
		if !earlier {
			last = append(last, candidate)
		}
	}
	return last
}

// LastWorkspaceWriters lists, of the steps WorkspaceWriters gives, those that
// wrote and whose write no other of them follows (a step another one needs
// wrote earlier). wrote says which steps did write in this run: a step a when
// left out did not. One step is the producer of the entry; more than one means
// writers nothing orders, none that no step wrote it.
func (j Job) LastWorkspaceWriters(reader, path string, wrote func(step string) bool) []Step {
	candidates, graph := j.workspaceWriters(reader, path)
	var writers []Step
	for _, candidate := range candidates {
		if wrote(candidate.Name) {
			writers = append(writers, candidate)
		}
	}
	return graph.lastWriters(writers)
}

// WorkspaceWriters lists the steps of the same group that the named step needs,
// directly or through others, and that write exactly path. An empty list means
// no step the reader waits for made that entry (a step it does not need, such
// as a parallel one, may have).
func (j Job) WorkspaceWriters(reader, path string) []Step {
	writers, _ := j.workspaceWriters(reader, path)
	return writers
}

func (j Job) workspaceWriters(reader, path string) ([]Step, *stepGraph) {
	graph := newStepGraph(j.AllSteps())
	start, exists := graph.steps[reader]
	if !exists {
		return nil, graph
	}
	return writersOf(graph.neededSameGroup(start), path), graph
}

// validateAllowFailureNeeds refuses allow_failure on a step that a deploy
// step needs, directly or through other steps: the deploy would go out after
// the step failed.
func validateAllowFailureNeeds(job Job, add addProblem) {
	// on_success runs after every ordinary step has succeeded or been allowed to
	// fail, so a step there that changes what runs would run after a failure.
	for _, after := range job.StepsOfPhase(PhaseOnSuccess) {
		if !contains(allowFailureRefused, after.Use) {
			continue
		}
		for _, ordinary := range job.Steps {
			if ordinary.AllowFailure {
				add(ordinary.Line, "allow_failure is not allowed on step %q: step %q of on_success.steps changes what runs, and it would run after a failure", ordinary.Name, after.Name)
			}
		}
		break
	}
	graph := newStepGraph(job.AllSteps())
	for _, allowed := range job.AllSteps() {
		if !allowed.AllowFailure {
			continue
		}
		for _, deploy := range job.AllSteps() {
			if !contains(allowFailureRefused, deploy.Use) {
				continue
			}
			graph.reach(deploy.Name)
			if graph.reachSet[deploy.Name][allowed.Name] {
				add(allowed.Line, "allow_failure is not allowed on step %q: step %q needs it and changes what runs, so it must not run after a failure", allowed.Name, deploy.Name)
				break
			}
		}
	}
}
