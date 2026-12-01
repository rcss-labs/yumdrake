package spec

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"
)

// The pre-rewrite analysis, kept as the oracle for the memoised one.
func oldNeededSameGroup(steps map[string]Step, step Step) []Step {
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

func oldLastWriters(steps map[string]Step, candidates []Step) []Step {
	var last []Step
	for _, candidate := range candidates {
		earlier := false
		for _, other := range candidates {
			if other.Name == candidate.Name {
				continue
			}
			for _, needed := range oldNeededSameGroup(steps, other) {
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

func TestTheStepGraphAnswersLikeTheOriginalSearchOnRandomGraphs(t *testing.T) {
	random := rand.New(rand.NewSource(7)) //nolint:gosec // fixed seed: a reproducible test graph
	for round := 0; round < 300; round++ {
		count := 2 + random.Intn(9)
		var list []Step
		for i := 0; i < count; i++ {
			// Names repeat now and then; needs may be cyclic or dangling.
			step := Step{Name: fmt.Sprintf("s%d", random.Intn(count+1)), Group: fmt.Sprintf("g%d", random.Intn(2))}
			for n := random.Intn(4); n > 0; n-- {
				step.Needs = append(step.Needs, Need{Step: fmt.Sprintf("s%d", random.Intn(count+2))})
			}
			list = append(list, step)
		}
		steps := map[string]Step{}
		for _, step := range list {
			if _, dup := steps[step.Name]; !dup {
				steps[step.Name] = step
			}
		}
		graph := newStepGraph(list)
		for _, step := range list {
			if got, want := graph.neededSameGroup(step), oldNeededSameGroup(steps, step); !reflect.DeepEqual(got, want) {
				t.Fatalf("round %d: neededSameGroup(%s) = %v, want %v", round, step.Name, got, want)
			}
		}
		if got, want := graph.lastWriters(list), oldLastWriters(steps, list); !reflect.DeepEqual(got, want) {
			t.Fatalf("round %d: lastWriters = %v, want %v", round, got, want)
		}
	}
}
