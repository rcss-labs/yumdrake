package spec

import (
	"fmt"
	"sort"
	"strings"
)

// RunJobSteps lists the run-job steps of the job, in file order. They are
// allowed only among the ordinary steps.
func (j Job) RunJobSteps() []Step {
	var steps []Step
	for _, step := range j.AllSteps() {
		if step.Use == "run-job" {
			steps = append(steps, step)
		}
	}
	return steps
}

// RunJobChildVersions works out the version text each group of the child job
// gets from a run-job step: same copies the version of the parent's group with
// the same id (parentVersions maps a group id of the parent job to its
// version), a mapping gives the text itself. The result holds an entry for
// every group of the child that needs a version, and only those; a problem
// says what is wrong.
func RunJobChildVersions(step Step, parent, child Job, parentVersions map[string]string) (map[string]string, []string) {
	var problems []string
	versions := map[string]string{}
	for _, group := range child.Groups {
		needs := child.GroupNeedsVersion(group.ID)
		switch {
		case step.Versions == "same":
			if !needs {
				continue
			}
			if _, namesake := parent.Group(group.ID); !namesake {
				problems = append(problems, fmt.Sprintf("group %q of job %q needs a version, but job %q has no group with that id: use versions: with a mapping", group.ID, child.ID, parent.ID))
				continue
			}
			version := parentVersions[group.ID]
			if version == "" {
				problems = append(problems, fmt.Sprintf("group %q of job %q needs a version, but group %q of job %q has none", group.ID, child.ID, group.ID, parent.ID))
				continue
			}
			versions[group.ID] = version
		case step.GroupVersions != nil:
			text, named := step.GroupVersions[group.ID]
			switch {
			case needs && (!named || text == ""):
				problems = append(problems, fmt.Sprintf("versions does not give group %q of job %q a version, and it needs one", group.ID, child.ID))
			case !needs && named:
				problems = append(problems, fmt.Sprintf("versions names group %q of job %q, which takes no version: none of its steps deploys one", group.ID, child.ID))
			case needs:
				versions[group.ID] = text
			}
		default:
			if needs {
				problems = append(problems, fmt.Sprintf("group %q of job %q needs a version: write versions: same or map it", group.ID, child.ID))
			}
		}
	}
	for _, name := range sortedKeys(step.GroupVersions) {
		if _, ok := child.Group(name); !ok {
			problems = append(problems, fmt.Sprintf("versions names group %q, which is not a group of job %q", name, child.ID))
		}
	}
	return versions, problems
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// CheckRunJobs checks the run-job steps of job against the other jobs of the
// repository (jobs maps a job id to its definition and includes job itself, as
// it is or would be). A step must name another job; the jobs it starts, and the
// jobs those start, must not lead back to job (a cycle is a problem of every
// job in it, because each is checked this way); at most MaxRunJobDepth levels
// are started below job; the versions and inputs the step gives must fit the
// child's groups and inputs (inputs are checked with sample values).
func CheckRunJobs(job Job, jobs map[string]Job) Problems {
	var problems Problems
	add := func(line int, format string, args ...any) {
		problems = append(problems, Problem{File: job.File, Line: line, Message: fmt.Sprintf(format, args...), OtherJob: true})
	}
	for _, step := range job.RunJobSteps() {
		if step.Job == job.ID {
			add(step.Line, "step %q starts job %q, which is this job: a job cannot start itself", step.Name, job.ID)
			continue
		}
		child, ok := jobs[step.Job]
		if !ok {
			add(step.Line, "step %q starts job %q, which is not a job of this repository", step.Name, step.Job)
			continue
		}
		if path := runJobCycle(job.ID, step.Job, jobs); path != nil {
			add(step.Line, "step %q starts job %q, which leads back to this job (%s): a job cannot start itself through other jobs", step.Name, step.Job, strings.Join(path, " -> "))
			continue
		}
		for _, problem := range checkRunJobStep(job, step, child) {
			add(step.Line, "step %q: %s", step.Name, problem)
		}
	}
	problems = append(problems, checkRunJobOrder(job, jobs)...)
	if len(job.RunJobSteps()) > 0 {
		if depth := runJobDepth(job.ID, jobs, map[string]bool{}); depth > MaxRunJobDepth {
			add(0, "job %q starts jobs %d levels deep, at most %d are allowed", job.ID, depth, MaxRunJobDepth)
		}
	}
	return problems.Sorted()
}

// RunJobDepth is how many levels of jobs the job starts below it (0 for a job
// that starts none).
func RunJobDepth(job Job, jobs map[string]Job) int {
	all := make(map[string]Job, len(jobs)+1)
	for id, other := range jobs {
		all[id] = other
	}
	all[job.ID] = job
	return runJobDepth(job.ID, all, map[string]bool{})
}

func runJobDepth(id string, jobs map[string]Job, visiting map[string]bool) int {
	if visiting[id] {
		return 0 // a cycle is reported on its own
	}
	visiting[id] = true
	defer delete(visiting, id)
	deepest := 0
	for _, step := range jobs[id].RunJobSteps() {
		if _, ok := jobs[step.Job]; !ok {
			continue
		}
		if level := 1 + runJobDepth(step.Job, jobs, visiting); level > deepest {
			deepest = level
		}
	}
	return deepest
}

// runJobCycle returns the path of job ids from start back to target when the
// jobs started from start lead to target, nil when they do not.
func runJobCycle(target, start string, jobs map[string]Job) []string {
	seen := map[string]bool{}
	var walk func(id string, path []string) []string
	walk = func(id string, path []string) []string {
		path = append(path, id)
		if id == target {
			return path
		}
		if seen[id] {
			return nil
		}
		seen[id] = true
		for _, step := range jobs[id].RunJobSteps() {
			if found := walk(step.Job, path); found != nil {
				return found
			}
		}
		return nil
	}
	found := walk(start, []string{target})
	return found
}

// checkRunJobStep checks versions and inputs of one step against the child.
func checkRunJobStep(parent Job, step Step, child Job) []string {
	var problems []string
	sampleVersions := map[string]string{}
	for _, group := range parent.Groups {
		sampleVersions[group.ID] = "1.0.0"
	}
	_, versionProblems := RunJobChildVersions(step, parent, child, sampleVersions)
	problems = append(problems, versionProblems...)
	if step.Versions == "same" {
		for _, group := range child.Groups {
			if _, namesake := parent.Group(group.ID); namesake && child.GroupNeedsVersion(group.ID) && !parent.GroupNeedsVersion(group.ID) {
				problems = append(problems, fmt.Sprintf("group %q of job %q needs a version, but group %q of job %q takes none: its steps deploy no version", group.ID, child.ID, group.ID, parent.ID))
			}
		}
	}
	// A value written with placeholders is known only when the run is made, so
	// it is checked then; here it stands for a value that fits.
	childSamples := child.SampleInputs()
	given := make(map[string]string, len(step.Inputs))
	for _, name := range sortedKeys(step.Inputs) {
		value := step.Inputs[name]
		if strings.ContainsAny(value, "{}") {
			if sample, declared := childSamples[name]; declared {
				value = sample
			}
		}
		given[name] = value
	}
	if _, inputProblems := child.CheckInputs(given); len(inputProblems) > 0 {
		problems = append(problems, fmt.Sprintf("inputs do not fit job %q: %s", child.ID, strings.Join(inputProblems, "; ")))
	}
	return problems
}

// StepsOrdered says whether one of the two steps needs the other, directly or
// through other steps (any scope: the file cannot know which services have
// legs; the plan checks that again with the legs of the run).
func (j Job) StepsOrdered(a, b string) bool {
	graph := newStepGraph(j.AllSteps())
	graph.reach(a)
	graph.reach(b)
	return graph.reachSet[a][b] || graph.reachSet[b][a]
}

// readOnlyActions change nothing a lock protects: a run-job step may run next
// to them.
var readOnlyActions = []string{"verify", "log-check"}

// jobsBelow lists the ids of the jobs a job starts, at any depth (not the job).
func jobsBelow(id string, jobs map[string]Job, seen map[string]bool) []string {
	var out []string
	for _, step := range jobs[id].RunJobSteps() {
		if seen[step.Job] {
			continue
		}
		seen[step.Job] = true
		out = append(out, step.Job)
		out = append(out, jobsBelow(step.Job, jobs, seen)...)
	}
	return out
}

// checkRunJobOrder refuses, when the files are read, what can already be seen
// to run two runs of one tree at once on the same thing without an order: the
// same job started twice, and a group of this job whose services a started job
// also lists, each with no step needing the other. The plan checks the rest
// (the locks the runs really take) when a run is created.
func checkRunJobOrder(job Job, jobs map[string]Job) Problems {
	var problems Problems
	add := func(line int, otherJob bool, format string, args ...any) {
		problems = append(problems, Problem{File: job.File, Line: line, Message: fmt.Sprintf(format, args...), OtherJob: otherJob})
	}
	starts := job.RunJobSteps()
	for i, first := range starts {
		for _, second := range starts[i+1:] {
			if first.Job == second.Job && !job.StepsOrdered(first.Name, second.Name) {
				add(second.Line, false, "steps %q and %q both start job %q and neither needs the other: they would run it twice at once", first.Name, second.Name, first.Job)
			}
		}
	}
	for _, start := range starts {
		below := append([]string{start.Job}, jobsBelow(start.Job, jobs, map[string]bool{job.ID: true})...)
		listed := map[string]bool{}
		mutating := map[string]bool{}
		for _, id := range below {
			other := jobs[id]
			for _, group := range other.Groups {
				for _, name := range group.Services {
					listed[name] = true
				}
			}
			for _, step := range other.AllSteps() {
				if step.Group != "" && !contains(readOnlyActions, step.Use) {
					if group, ok := other.Group(step.Group); ok {
						for _, name := range group.Services {
							mutating[name] = true
						}
					}
				}
			}
		}
		for _, step := range job.AllSteps() {
			if step.Group == "" || step.Phase() != PhaseRun || contains(readOnlyActions, step.Use) || job.StepsOrdered(step.Name, start.Name) {
				continue
			}
			group, ok := job.Group(step.Group)
			if !ok {
				continue
			}
			for _, name := range group.Services {
				if listed[name] && mutating[name] {
					add(start.Line, true, "steps %q and %q both change service %q and neither needs the other: %s starts job %q, which changes it too", step.Name, start.Name, name, start.Name, start.Job)
					break
				}
			}
		}
	}
	return problems
}
