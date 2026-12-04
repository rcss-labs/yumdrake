package engine

import (
	"fmt"
	"sort"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// AllowedFailure is a leg that failed its last try on a step with
// allow_failure: the run goes on as if it had succeeded and names it.
type AllowedFailure struct {
	Step, Service, Short string
}

// SucceededWithWarningsPrefix starts the end reason of a run that succeeded
// although legs of steps with allow_failure failed.
const SucceededWithWarningsPrefix = notify.SucceededWithWarningsPrefix

// maxListedAllowedServices is how many services of one step an end reason names.
const maxListedAllowedServices = 5

// allowedStepIDs are the ids of the steps with allow_failure.
func allowedStepIDs(steps []store.RunStep) map[int64]bool {
	var ids map[int64]bool
	for _, s := range steps {
		if s.AllowFailure {
			if ids == nil {
				ids = map[int64]bool{}
			}
			ids[s.ID] = true
		}
	}
	return ids
}

// isAllowedFailure says the leg is a failed leg of a step with allow_failure.
// Only failed legs are allowed: unknown, cancelled and skipped never are. A
// failed leg that still has tries left is not asked about here (Decide shows it
// as the pending leg it is about to become).
func isAllowedFailure(l store.Leg, allowed map[int64]bool) bool {
	return l.Kind == "step" && l.State == legFailed && l.StepID != nil && allowed[*l.StepID]
}

// AllowedFailures lists the failed legs of steps with allow_failure, by step
// position and then service.
func AllowedFailures(steps []store.RunStep, legs []store.Leg) []AllowedFailure {
	allowed := allowedStepIDs(steps)
	if len(allowed) == 0 {
		return nil
	}
	position := map[int64]int{}
	name := map[int64]string{}
	for _, s := range steps {
		position[s.ID], name[s.ID] = s.Position, s.Name
	}
	var found []store.Leg
	for _, l := range legs {
		if isAllowedFailure(l, allowed) {
			found = append(found, l)
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		pi, pj := position[*found[i].StepID], position[*found[j].StepID]
		if pi != pj {
			return pi < pj
		}
		return found[i].Service < found[j].Service
	})
	out := make([]AllowedFailure, len(found))
	for i, l := range found {
		out[i] = AllowedFailure{Step: name[*l.StepID], Service: l.Service, Short: l.FailureShort}
	}
	return out
}

// AllowedWarningsReason words allowed failures as the end reason of a run that
// succeeded: "Succeeded with warnings: warm-cache failed for api, web; ...".
func AllowedWarningsReason(failures []AllowedFailure) string {
	var order []string
	services := map[string][]string{}
	for _, f := range failures {
		if _, seen := services[f.Step]; !seen {
			order = append(order, f.Step)
		}
		services[f.Step] = append(services[f.Step], f.Service)
	}
	parts := make([]string, 0, len(order))
	for _, step := range order {
		listed := services[step]
		more := 0
		if len(listed) > maxListedAllowedServices {
			listed, more = listed[:maxListedAllowedServices], len(listed)-maxListedAllowedServices
		}
		part := step + " failed for " + strings.Join(listed, ", ")
		if more > 0 {
			part += fmt.Sprintf(" and %d more", more)
		}
		parts = append(parts, part)
	}
	return SucceededWithWarningsPrefix + strings.Join(parts, "; ")
}
