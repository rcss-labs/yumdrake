package engine

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// subtreeResources are the locks the job a run-job step starts takes, with those
// of every job below it: the step stands for all of them.
func subtreeResources(child PlannedChild) map[string]string {
	out := map[string]string{}
	for _, member := range append([]PlannedChild{child}, Descendants(child.Children)...) {
		for _, resource := range member.LockResources {
			if out[resource] == "" {
				out[resource] = member.ResourceServices[resource]
			}
		}
	}
	return out
}

// resourcesOverlap says whether two locks name the same thing: the same text,
// or a prefix lock (S3 prefix, k8s namespace) and a lock inside it (as store.AcquireLocks compares).
func resourcesOverlap(a, b string) bool {
	if a == b {
		return true
	}
	prefix := func(p, q string) bool {
		return (strings.HasPrefix(p, "s3://") || strings.HasPrefix(p, "k8s:")) && strings.HasSuffix(p, "/") && strings.HasPrefix(q, p)
	}
	return prefix(a, b) || prefix(b, a)
}

// stepOrder answers whether one planned step is guaranteed to have ended before
// the other starts, through the needs of the planned steps. A need ends the
// earlier step before the later starts whatever the earlier one's end was: a
// need on a step that failed or was skipped (without being allowed to fail)
// skips the later step instead of starting it, so it never overlaps, and a step
// the run left out (a when that is false) has its needs passed on to the steps
// that needed it (keptNeeds), so the order through it is kept. A per-service
// need orders only the same service's legs, so it counts only when the later
// step has a leg for every service the earlier one has.
type stepOrder struct {
	needs    map[string][]spec.Need
	services map[string]map[string]bool
}

func newStepOrder(built Built) stepOrder {
	order := stepOrder{needs: map[string][]spec.Need{}, services: map[string]map[string]bool{}}
	byIndex := map[int64]string{}
	for i, step := range built.Steps {
		byIndex[int64(i)] = step.Name
		var needs []spec.Need
		_ = json.Unmarshal(step.Needs, &needs) // written by Build
		order.needs[step.Name] = needs
		order.services[step.Name] = map[string]bool{}
	}
	for _, leg := range built.Legs {
		if leg.StepID != nil {
			order.services[byIndex[*leg.StepID]][leg.Service] = true
		}
	}
	return order
}

func (o stepOrder) after(later, earlier string, seen map[string]bool) bool {
	if seen[later] {
		return false
	}
	seen[later] = true
	for _, need := range o.needs[later] {
		if need.Scope == "service" {
			covered := true
			for service := range o.services[need.Step] {
				if !o.services[later][service] {
					covered = false
				}
			}
			if !covered {
				continue
			}
		}
		if need.Step == earlier || o.after(need.Step, earlier, seen) {
			return true
		}
	}
	return false
}

func (o stepOrder) ordered(a, b string) bool {
	return o.after(a, b, map[string]bool{}) || o.after(b, a, map[string]bool{})
}

// orderingProblems finds the steps of a job's plan that would change one thing
// at the same time without an order: two runs of one tree take no locks of their
// own (the root holds them all), so nothing else would keep them apart. Every
// ordinary step with a leg on a lock that a run-job step's job (or a job below
// it) takes must be ordered against that step through needs, and two run-job
// steps whose jobs share a lock must be ordered too. The steps of on_failure,
// on_success and always run after the ordinary steps and are ordered already.
func orderingProblems(job spec.Job, built Built, children []PlannedChild) spec.Problems {
	if len(children) == 0 {
		return nil
	}
	order := newStepOrder(built)
	childStep := map[string]PlannedChild{}
	for _, child := range children {
		childStep[child.Step] = child
	}
	var problems spec.Problems
	report := func(a, b, resource, service string) {
		what := fmt.Sprintf("lock %s", resource)
		if service != "" {
			what = fmt.Sprintf("service %q", service)
		}
		problems = append(problems, spec.Problem{File: job.File, Message: fmt.Sprintf(
			"steps %q and %q both change %s and neither needs the other: they would run at the same time", a, b, what)})
	}
	for _, child := range children {
		mine := subtreeResources(child)
		for _, step := range built.Steps {
			if step.Name == child.Step || step.Phase != spec.PhaseRun {
				continue
			}
			if other, isRunJob := childStep[step.Name]; isRunJob {
				if step.Name < child.Step { // each pair once
					continue
				}
				for resource, service := range mine {
					for theirs, theirService := range subtreeResources(other) {
						if resourcesOverlap(resource, theirs) && !order.ordered(step.Name, child.Step) {
							report(child.Step, other.Step, resource, firstNonEmpty(service, theirService))
						}
					}
				}
				continue
			}
			for _, resource := range built.StepResources[step.Name] {
				for held, service := range mine {
					if resourcesOverlap(resource, held) && !order.ordered(step.Name, child.Step) {
						report(step.Name, child.Step, resource, firstNonEmpty(built.ResourceServices[resource], service))
					}
				}
			}
		}
	}
	return dedupeProblems(problems)
}

func dedupeProblems(problems spec.Problems) spec.Problems {
	seen := map[string]bool{}
	var out spec.Problems
	for _, problem := range problems {
		if !seen[problem.Message] {
			seen[problem.Message] = true
			out = append(out, problem)
		}
	}
	slices.SortFunc(out, func(a, b spec.Problem) int { return strings.Compare(a.Message, b.Message) })
	return out
}

// reservedTextProblems refuses ChildRunToken in the versions and input values of
// a run: it would be taken for the number of a started run.
func reservedTextProblems(job spec.Job, sel Selection, given map[string]string) spec.Problems {
	var problems spec.Problems
	refuse := func(what string) {
		problems = append(problems, spec.Problem{File: job.File, Message: fmt.Sprintf("%s holds the text %s, which is reserved", what, spec.ReservedRunToken)})
	}
	for _, name := range slices.Sorted(maps.Keys(given)) {
		if spec.ContainsReservedRunToken(given[name]) {
			refuse(fmt.Sprintf("input %s", name))
		}
	}
	for _, group := range slices.Sorted(maps.Keys(sel)) {
		entry := sel[group]
		if spec.ContainsReservedRunToken(entry.Version) {
			refuse(fmt.Sprintf("the version of group %s", group))
		}
		for service, version := range entry.Services {
			if spec.ContainsReservedRunToken(version) {
				refuse(fmt.Sprintf("the version of service %s", service))
			}
		}
	}
	return problems
}
