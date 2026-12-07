package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

// requires.go decides a job's requires entries (spec.Job.Requires) for a run:
// whether, for each service and version the run is about to deploy, an earlier
// run of the required job qualifies. The store reads the facts
// (store.RequiredAttempts, store.RequiredRuns); judgeEntry applies the rules
// and words the refusal, so the rules can be tested without a database.
//
// Who sees what: the lines name only the run number, environment, service,
// version, state and age of other runs. Every route that lists runs asks only
// for auth.View with no target, so whoever can sign in already sees all of
// that; the logs, end reasons and step names of the other runs stay out of the
// lines. If run visibility is ever narrowed by folder, the lines built below
// must fall back to "...: not met" (without the run number) for the runs the
// requester may not see.

// requiresTargetText is where the entry looks: "staging" for a label,
// "stg-01" for an environment.
func requiresTargetText(entry spec.Requirement) string { return entry.Target() }

// stateText writes a run state in words ("partially_succeeded" is "partially succeeded").
func stateText(state string) string { return strings.ReplaceAll(state, "_", " ") }

// ageText is how long ago in words, for a run that finished d ago.
func ageText(d time.Duration) string {
	if d >= 24*time.Hour {
		days := int(d / (24 * time.Hour))
		if days == 1 {
			return "1 day ago"
		}
		return fmt.Sprintf("%d days ago", days)
	}
	hours := int(d / time.Hour)
	switch {
	case hours < 1:
		return "less than an hour ago"
	case hours == 1:
		return "1 hour ago"
	}
	return fmt.Sprintf("%d hours ago", hours)
}

// shortAgeText is ageText in the short form of the whole-run sentence: 3h, 2d, 10m.
func shortAgeText(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
	case d >= time.Hour:
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	case d >= time.Minute:
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	}
	return "<1m ago"
}

// attemptProblem says why the attempt does not satisfy the entry for its
// service ("" when it does). The rules are the spec's "A run qualifies for
// service S at version V when": the run did not end failed (a run that failed
// afterwards never qualifies), every ordinary leg of the service succeeded, no
// run-job leg failed, no restore that includes the service has started or is
// open, and it finished within the entry's limit.
func attemptProblem(entry spec.Requirement, a store.RequiredAttempt, now time.Time) string {
	if a.State == "failed" || !a.LegsSucceeded || a.RunJobFailed {
		return fmt.Sprintf("run #%d in %s did not succeed for it (%s)", a.RunID, a.Environment, stateText(a.State))
	}
	if a.RestoredBy != 0 {
		return fmt.Sprintf("run #%d in %s was restored by run #%d", a.RunID, a.Environment, a.RestoredBy)
	}
	if entry.Within > 0 && now.Sub(a.FinishedAt) > entry.Within {
		return fmt.Sprintf("run #%d in %s succeeded %s; the limit is %s", a.RunID, a.Environment, ageText(now.Sub(a.FinishedAt)), entry.WithinText)
	}
	return ""
}

// serviceVerdict is the verdict of one entry for one service at one version:
// the run that satisfies it, or the reason none does (the line without the
// service name).
type serviceVerdict struct {
	Met    *store.RequiresMet
	Reason string
}

// judgeService decides one service at one version from the attempts of the
// entry's environments. The newest attempt in each environment is the only one
// the store returns; the entry is met when any of them qualifies (the newest
// such), otherwise the reason is the newest attempt's.
func judgeService(index int, entry spec.Requirement, target store.ServiceVersion, attempts []store.RequiredAttempt, now time.Time) serviceVerdict {
	var qualifying *store.RequiredAttempt
	var newest *store.RequiredAttempt
	var newestProblem string
	for i := range attempts {
		a := &attempts[i]
		if a.Service != target.Service || a.Version != target.Version {
			continue
		}
		problem := attemptProblem(entry, *a, now)
		if problem == "" && (qualifying == nil || a.FinishedAt.After(qualifying.FinishedAt)) {
			qualifying = a
		}
		if newest == nil || a.FinishedAt.After(newest.FinishedAt) {
			newest, newestProblem = a, problem
		}
	}
	if qualifying != nil {
		return serviceVerdict{Met: &store.RequiresMet{
			Entry: index, Job: entry.Job, Service: target.Service, Version: target.Version,
			RunID: qualifying.RunID, Environment: qualifying.Environment, FinishedAt: qualifying.FinishedAt,
		}}
	}
	if newest == nil {
		return serviceVerdict{Reason: fmt.Sprintf("no run of %s in %s has deployed it", entry.Job, requiresTargetText(entry))}
	}
	return serviceVerdict{Reason: newestProblem}
}

// judgeEntry decides one requires entry from the facts the store returned: the
// runs that satisfy it (one per service for same_version: true, one run for
// false), or what is not met.
func judgeEntry(index int, entry spec.Requirement, targets []store.ServiceVersion, attempts []store.RequiredAttempt, runs []store.RequiredRun, now time.Time) ([]store.RequiresMet, *RequiresUnmet) {
	if !entry.SameVersion {
		return judgeWholeRun(index, entry, runs, now)
	}
	var met []store.RequiresMet
	var items []string
	for _, target := range sortedTargets(targets) {
		verdict := judgeService(index, entry, target, attempts, now)
		if verdict.Met != nil {
			met = append(met, *verdict.Met)
			continue
		}
		items = append(items, fmt.Sprintf("%s %s: %s", target.Service, target.Version, verdict.Reason))
	}
	if len(items) > 0 {
		return nil, &RequiresUnmet{
			Entry:  index,
			Header: fmt.Sprintf("This run needs %s to have succeeded in %s first (requires):", entry.Job, requiresTargetText(entry)),
			Items:  items,
		}
	}
	return met, nil
}

// judgeWholeRun decides an entry with same_version: false: some run of the job
// in a matching environment ended succeeded within the limit, was not restored
// (any service) and is the newest finished run of the job there.
func judgeWholeRun(index int, entry spec.Requirement, runs []store.RequiredRun, now time.Time) ([]store.RequiresMet, *RequiresUnmet) {
	var newest *store.RequiredRun
	var best *store.RequiredRun
	for i := range runs {
		r := &runs[i]
		if newest == nil || r.FinishedAt.After(newest.FinishedAt) {
			newest = r
		}
		inTime := entry.Within <= 0 || now.Sub(r.FinishedAt) <= entry.Within
		if r.State == "succeeded" && r.RestoredBy == 0 && inTime && (best == nil || r.FinishedAt.After(best.FinishedAt)) {
			best = r
		}
	}
	if best != nil {
		return []store.RequiresMet{{Entry: index, Job: entry.Job, RunID: best.RunID, Environment: best.Environment, FinishedAt: best.FinishedAt}}, nil
	}
	head := fmt.Sprintf("This run needs a run of %s in %s that succeeded", entry.Job, requiresTargetText(entry))
	if entry.Within > 0 {
		head += " in the last " + entry.WithinText
	}
	head += " (requires): "
	var tail string
	switch {
	case newest == nil:
		tail = "there is none."
	case newest.State != "succeeded":
		tail = fmt.Sprintf("the newest, run #%d, ended %s %s.", newest.RunID, stateText(newest.State), shortAgeText(now.Sub(newest.FinishedAt)))
	case newest.RestoredBy != 0:
		tail = fmt.Sprintf("the newest, run #%d, was restored by run #%d.", newest.RunID, newest.RestoredBy)
	default:
		tail = fmt.Sprintf("the newest, run #%d, finished %s.", newest.RunID, shortAgeText(now.Sub(newest.FinishedAt)))
	}
	return nil, &RequiresUnmet{Entry: index, Header: head + tail}
}

// allowedByRequiresLine words the run line that names the runs that satisfied
// the entries: "Allowed by requires: run #812 of deploy-backends in stg-01
// (api 1.4.2, worker 1.4.2)." Empty when there are none.
func allowedByRequiresLine(met []store.RequiresMet) string {
	if len(met) == 0 {
		return ""
	}
	type source struct {
		run      int64
		job, env string
	}
	var order []source
	services := map[source][]string{}
	for _, m := range met {
		key := source{m.RunID, m.Job, m.Environment}
		if _, seen := services[key]; !seen {
			order = append(order, key)
			services[key] = nil
		}
		if m.Service != "" {
			services[key] = append(services[key], m.Service+" "+m.Version)
		}
	}
	parts := make([]string, len(order))
	for i, key := range order {
		parts[i] = fmt.Sprintf("run #%d of %s in %s", key.run, key.job, key.env)
		if len(services[key]) > 0 {
			parts[i] += " (" + strings.Join(services[key], ", ") + ")"
		}
	}
	return "Allowed by requires: " + strings.Join(parts, "; ") + "."
}

// requiresMetRunIDs lists the ids of the runs that satisfied the entries, each once, in order.
func requiresMetRunIDs(met []store.RequiresMet) []int64 {
	ids := []int64{}
	for _, m := range met {
		if !slices.Contains(ids, m.RunID) {
			ids = append(ids, m.RunID)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// encodeRequiresMet is the JSON runs.requires_met holds: "[]" for none.
func encodeRequiresMet(met []store.RequiresMet) []byte {
	if len(met) == 0 {
		return []byte("[]")
	}
	encoded, err := json.Marshal(met)
	if err != nil { // a slice of plain structs cannot fail to encode
		panic(fmt.Sprintf("encode requires_met: %v", err))
	}
	return encoded
}

// requiresEnvironments lists the environments of today's inventory an entry
// looks in: those with its label, or the one it names. The label is read from
// the inventory as it is now, not as it was when the required run ran.
func requiresEnvironments(entry spec.Requirement, inv spec.Inventory) []string {
	var names []string
	for _, env := range inv.Environments {
		if (entry.Label != "" && env.Label == entry.Label) || (entry.Environment != "" && env.Name == entry.Environment) {
			names = append(names, env.Name)
		}
	}
	return names
}

// requiresReason is the end reason of a queued run that no longer meets its
// entries: the items of each unmet entry (its whole sentence when it has none)
// joined with "; ".
func requiresReason(err *RequiresError) string {
	var parts []string
	for _, unmet := range err.Unmet {
		if len(unmet.Items) == 0 {
			parts = append(parts, unmet.Header)
			continue
		}
		parts = append(parts, unmet.Items...)
	}
	return "No longer allowed by requires: " + strings.Join(parts, "; ")
}

// prefixRequires returns a copy of err with prefix before every line, so a
// refusal that belongs to a job the run starts says which one.
func prefixRequires(err *RequiresError, prefix string) *RequiresError {
	prefixed := &RequiresError{Unmet: make([]RequiresUnmet, len(err.Unmet))}
	for i, unmet := range err.Unmet {
		prefixed.Unmet[i] = RequiresUnmet{Entry: unmet.Entry, Header: prefix + unmet.Header}
		for _, item := range unmet.Items {
			prefixed.Unmet[i].Items = append(prefixed.Unmet[i].Items, prefix+item)
		}
	}
	return prefixed
}

// requiredSource finds the job source of a required job by the id the entry
// writes. Runs are matched by this source, never by the id text they recorded,
// so a job renamed since keeps its history. 0 when no such job exists (nothing
// can have run, so nothing is met).
func requiredSource(ctx context.Context, db store.DBTX, job string) (int64, error) {
	source, err := store.GetJobSourceByJobID(ctx, db, job)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("find job %s for requires: %w", job, err)
	}
	return source.ID, nil
}

// checkRequires evaluates the entries of job that apply to a run in an
// environment with label, for the services and versions the run is about to
// get. It returns the runs that satisfy them (for requires_met) or, when some
// entry is not met, a *RequiresError listing every such entry. inv is the
// inventory as it is now. It writes nothing.
func (e *Engine) checkRequires(ctx context.Context, db store.DBTX, job spec.Job, label string, inv spec.Inventory, targets []store.ServiceVersion, now time.Time) ([]store.RequiresMet, *RequiresError, error) {
	var met []store.RequiresMet
	var unmet []RequiresUnmet
	for _, index := range job.RequiresFor(label) {
		entry := job.Requires[index]
		source, err := requiredSource(ctx, db, entry.Job)
		if err != nil {
			return nil, nil, err
		}
		environments := requiresEnvironments(entry, inv)
		var attempts []store.RequiredAttempt
		var runs []store.RequiredRun
		if source != 0 {
			if entry.SameVersion {
				attempts, err = store.RequiredAttempts(ctx, db, source, environments, targets)
			} else {
				runs, err = store.RequiredRuns(ctx, db, source, environments)
			}
			if err != nil {
				return nil, nil, err
			}
		}
		entryMet, entryUnmet := judgeEntry(index, entry, targets, attempts, runs, now)
		if entryUnmet != nil {
			unmet = append(unmet, *entryUnmet)
			continue
		}
		met = append(met, entryMet...)
	}
	if len(unmet) > 0 {
		return nil, &RequiresError{Unmet: unmet}, nil
	}
	return met, nil, nil
}

// requiredTargets lists, sorted and once each, the services and versions of the
// run's ordinary step legs that carry a version: what the run is about to
// deploy. ordinary says whether the step with the given id (or, before the run
// is stored, index) belongs to the ordinary phase; the legs of the on_failure,
// on_success and always blocks are not looked at.
func requiredTargets(legs []store.Leg, ordinary func(stepID int64) bool) []store.ServiceVersion {
	var targets []store.ServiceVersion
	for _, l := range legs {
		if l.Kind != "step" || l.StepID == nil || l.Service == "" || l.Version == "" || !ordinary(*l.StepID) {
			continue
		}
		target := store.ServiceVersion{Service: l.Service, Version: l.Version}
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	return sortedTargets(targets)
}

// sortedTargets returns the targets by service and then version, leaving the argument alone.
func sortedTargets(targets []store.ServiceVersion) []store.ServiceVersion {
	sorted := slices.Clone(targets)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Service != sorted[j].Service {
			return sorted[i].Service < sorted[j].Service
		}
		return sorted[i].Version < sorted[j].Version
	})
	return sorted
}

// builtTargets are the targets of a run that is planned but not stored: step
// legs refer to their step by its index in built.Steps.
func builtTargets(built Built) []store.ServiceVersion {
	return requiredTargets(built.Legs, func(index int64) bool {
		return index >= 0 && index < int64(len(built.Steps)) && built.Steps[index].Phase == store.PhaseRun
	})
}

// storedTargets are the targets of a stored run.
func storedTargets(steps []store.RunStep, legs []store.Leg) []store.ServiceVersion {
	ordinary := map[int64]bool{}
	for _, s := range steps {
		ordinary[s.ID] = s.Phase == store.PhaseRun || s.Phase == ""
	}
	return requiredTargets(legs, func(id int64) bool { return ordinary[id] })
}

// RequiresVerdicts works out, for the tags of each service in tags, whether a
// run of job in envName could deploy it under job's requires entries with
// same_version: true, with one query per applying entry for all the services
// and tags. Entries with same_version: false say nothing about a version and
// are not shown. The reason is the line the refusal would carry, without the
// service name and version.
func (e *Engine) RequiresVerdicts(ctx context.Context, db store.DBTX, job spec.Job, jobSourceID int64, envName string, inventory spec.Inventory, tags map[string][]string) (RequiresAnnotation, error) {
	environment, known := inventory.Environment(envName)
	if !known {
		return RequiresAnnotation{}, nil
	}
	var wanted []store.ServiceVersion
	services := make([]string, 0, len(tags))
	for service := range tags {
		services = append(services, service)
	}
	sort.Strings(services)
	for _, service := range services {
		for _, tag := range tags[service] {
			wanted = append(wanted, store.ServiceVersion{Service: service, Version: tag})
		}
	}
	var annotation RequiresAnnotation
	now := e.now()
	for _, index := range job.RequiresFor(environment.Label) {
		entry := job.Requires[index]
		if !entry.SameVersion {
			continue
		}
		note := fmt.Sprintf("Only versions that %s finished in %s can run here.", entry.Job, requiresTargetText(entry))
		if !slices.Contains(annotation.Notes, note) {
			annotation.Notes = append(annotation.Notes, note)
		}
		if annotation.Verdicts == nil {
			annotation.Verdicts = map[string]map[string]versions.RequiresVerdict{}
		}
		source, err := requiredSource(ctx, db, entry.Job)
		if err != nil {
			return RequiresAnnotation{}, err
		}
		var attempts []store.RequiredAttempt
		if source != 0 {
			if attempts, err = store.RequiredAttempts(ctx, db, source, requiresEnvironments(entry, inventory), wanted); err != nil {
				return RequiresAnnotation{}, err
			}
		}
		for _, target := range wanted {
			verdict := judgeService(index, entry, target, attempts, now)
			byTag := annotation.Verdicts[target.Service]
			if byTag == nil {
				byTag = map[string]versions.RequiresVerdict{}
				annotation.Verdicts[target.Service] = byTag
			}
			current, seen := byTag[target.Version]
			if !seen {
				current = versions.RequiresVerdict{OK: true}
			}
			if verdict.Met == nil {
				current.OK = false
				if current.Reason != "" {
					current.Reason += "; "
				}
				current.Reason += verdict.Reason
			}
			byTag[target.Version] = current
		}
	}
	return annotation, nil
}
