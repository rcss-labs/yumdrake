package spec

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// MaxRequires is the most entries a job's requires list may have.
const MaxRequires = 5

// Requirement is one entry of a job's requires list: a run of Job that must
// have succeeded, in an environment with Label (or in Environment), before a
// run of this job in an environment with one of WhenLabels may start.
type Requirement struct {
	Job         string        `json:"job"`
	Label       string        `json:"label,omitempty"`
	Environment string        `json:"environment,omitempty"`
	WhenLabels  []string      `json:"when_labels"`
	SameVersion bool          `json:"same_version"`
	Within      time.Duration `json:"within,omitempty"`      // 0: no limit
	WithinText  string        `json:"within_text,omitempty"` // as written, such as 7d
	Line        int           `json:"line,omitempty"`
}

// Target is the label or the environment the required run must have been in.
func (r Requirement) Target() string {
	if r.Label != "" {
		return r.Label
	}
	return r.Environment
}

// AppliesTo says whether the entry is for runs in an environment with label.
func (r Requirement) AppliesTo(label string) bool { return contains(r.WhenLabels, label) }

// RequiresFor lists the indexes of the entries that apply to a run in an
// environment with label.
func (j Job) RequiresFor(label string) []int {
	var indexes []int
	for i, entry := range j.Requires {
		if entry.AppliesTo(label) {
			indexes = append(indexes, i)
		}
	}
	return indexes
}

// parseWithin reads the within field: a whole number followed by h or d, from
// 1h to 365d, no leading zero or sign.
func parseWithin(text string) (time.Duration, bool) {
	if len(text) < 2 || text[0] < '1' || text[0] > '9' {
		return 0, false
	}
	unit := time.Hour
	if text[len(text)-1] == 'd' {
		unit = 24 * time.Hour
	} else if text[len(text)-1] != 'h' {
		return 0, false
	}
	digits := text[:len(text)-1]
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	count, err := strconv.Atoi(digits)
	if err != nil || count < 1 {
		return 0, false
	}
	value := time.Duration(count) * unit
	if count > 1_000_000 || value > 365*24*time.Hour {
		return 0, false
	}
	return value, true
}

const requiresWhenMissing = "requires[%d].when.labels is required: say which runs of this job the rule is for"

func selfRequiresMessage(index int, target string) string {
	return fmt.Sprintf("requires[%d] asks for a run in %s before a run in %s; it could never start", index, target, target)
}

// requires reads the requires list of the job with id jobID.
func (p *parser) requires(n *yaml.Node, jobID string) []Requirement {
	items := p.sequence(n, "requires")
	if len(items) > MaxRequires {
		p.add(n.Line, "requires: at most %d entries", MaxRequires)
	}
	var entries []Requirement
	for i, item := range items {
		entry, ok := p.requirement(item, i, jobID)
		if !ok {
			continue
		}
		for j, earlier := range entries {
			if earlier.Job == entry.Job && earlier.Label == entry.Label && earlier.Environment == entry.Environment && earlier.Target() != "" && overlaps(earlier.WhenLabels, entry.WhenLabels) {
				p.add(item.Line, "requires[%d] repeats requires[%d]", i, j)
				break
			}
		}
		entries = append(entries, entry)
	}
	return entries
}

func overlaps(a, b []string) bool {
	for _, value := range a {
		if contains(b, value) {
			return true
		}
	}
	return false
}

// writtenOut reads a name that may not hold a placeholder.
func (p *parser) writtenOut(n *yaml.Node, context string) string {
	value := p.text(n, context)
	if strings.ContainsAny(value, "{}") {
		p.add(n.Line, "%s %q must be written out: a placeholder is not allowed", context, value)
		return ""
	}
	return value
}

// requirement reads entry number index; ok is false when the entry is not a mapping.
func (p *parser) requirement(n *yaml.Node, index int, jobID string) (Requirement, bool) {
	fields := p.fields(n, fmt.Sprintf("requires[%d]", index), requiresFields...)
	if fields == nil {
		return Requirement{}, false
	}
	context := func(field string) string { return fmt.Sprintf("requires[%d].%s", index, field) }
	entry := Requirement{SameVersion: true, Line: n.Line}

	if node := p.require(fields, n, "job"); node != nil {
		entry.Job = p.writtenOut(node, context("job"))
		if entry.Job != "" && !namePattern.MatchString(entry.Job) {
			p.add(node.Line, "%s %q is not a job id: use lower-case letters, digits and hyphens", context("job"), entry.Job)
		}
	}

	labelNode, environmentNode := fields["label"], fields["environment"]
	switch {
	case labelNode != nil && environmentNode != nil:
		p.add(n.Line, "requires[%d]: write label or environment, not both", index)
	case labelNode == nil && environmentNode == nil:
		p.add(n.Line, "requires[%d]: label or environment is required", index)
	case labelNode != nil:
		if p.writtenOut(labelNode, context("label")) != "" {
			entry.Label = p.label(labelNode)
		}
	default:
		if p.writtenOut(environmentNode, context("environment")) != "" {
			entry.Environment = p.name(environmentNode, context("environment"))
		}
	}

	var whenNode *yaml.Node
	if node := fields["when"]; node != nil {
		whenNode = p.fields(node, context("when"), requiresWhen...)["labels"]
	}
	if whenNode == nil || whenNode.Kind == yaml.SequenceNode && len(whenNode.Content) == 0 {
		line := n.Line
		if whenNode != nil {
			line = whenNode.Line
		}
		p.add(line, requiresWhenMissing, index)
	} else {
		entry.WhenLabels = p.labels(whenNode, context("when.labels"))
	}

	if node := fields["same_version"]; node != nil {
		if value := p.boolean(node, context("same_version")); value != nil {
			entry.SameVersion = *value
		}
	}

	if node := fields["within"]; node != nil {
		text := p.text(node, context("within"))
		if text != "" {
			if within, ok := parseWithin(text); ok {
				entry.Within, entry.WithinText = within, text
			} else {
				p.add(node.Line, "%s %q is not a time such as 12h or 7d (1h to 365d)", context("within"), text)
			}
		}
	} else if !entry.SameVersion {
		p.add(n.Line, "requires[%d]: within is required when same_version is false", index)
	}

	if entry.Label != "" && entry.Job == jobID && entry.AppliesTo(entry.Label) {
		p.add(n.Line, "%s", selfRequiresMessage(index, entry.Label))
	}
	return entry, true
}

// validateRequires is the part of the rules that needs the whole job and the
// inventory. Entries naming other jobs are finished by CheckRequires.
func validateRequires(job Job, inv Inventory, add addProblem) {
	needsVersion := false
	for _, group := range job.Groups {
		if job.GroupNeedsVersion(group.ID) {
			needsVersion = true
		}
	}
	for i, entry := range job.Requires {
		for _, label := range entry.WhenLabels {
			if !contains(job.Labels, label) {
				add(entry.Line, "requires[%d].when.labels contains %q, which is not in environment.labels", i, label)
			}
		}
		if entry.SameVersion && !needsVersion {
			add(entry.Line, "requires[%d]: same_version needs a group with a version; write same_version: false and within", i)
		}
		if entry.Job != job.ID {
			// The other job's labels are known only in the sync (CheckRequires),
			// but an environment the inventory lacks is known here.
			if entry.Environment != "" {
				if _, ok := inventoryEnvironment(inv, entry.Environment); !ok {
					add(entry.Line, "requires[%d].environment %q is not an environment job %s can run in", i, entry.Environment, entry.Job)
				}
			}
			continue
		}
		checkRequiredTarget(i, entry, job, inv, func(message string) { add(entry.Line, "%s", message) })
	}
}

func inventoryEnvironment(inv Inventory, name string) (Environment, bool) {
	for _, environment := range inv.Environments {
		if environment.Name == name {
			return environment, true
		}
	}
	return Environment{}, false
}

// checkRequiredTarget says whether the label or environment of entry is one
// the required job offers, and whether an entry of the job on itself could
// ever start (a self entry via the label of an environment).
func checkRequiredTarget(index int, entry Requirement, required Job, inv Inventory, report func(string)) {
	if entry.Label != "" {
		if !contains(required.Labels, entry.Label) {
			report(fmt.Sprintf("requires[%d].label %q is not a label of job %s", index, entry.Label, required.ID))
		}
		return
	}
	environment, ok := inventoryEnvironment(inv, entry.Environment)
	if !ok || !contains(required.Labels, environment.Label) {
		report(fmt.Sprintf("requires[%d].environment %q is not an environment job %s can run in", index, entry.Environment, required.ID))
		return
	}
	if entry.Job == required.ID && entry.AppliesTo(environment.Label) {
		report(selfRequiresMessage(index, environment.Label))
	}
}

// CheckRequires checks the entries of job that name other jobs against the
// jobs of the repository (jobs maps a job id to its definition and includes
// job itself, as it is or would be): the job exists, and the label or
// environment is one it offers. Entries on the job itself are ValidateJob's.
func CheckRequires(job Job, jobs map[string]Job, inv Inventory) Problems {
	var problems Problems
	for i, entry := range job.Requires {
		if entry.Job == job.ID {
			continue
		}
		report := func(message string) {
			problems = append(problems, Problem{File: job.File, Line: entry.Line, Message: message, OtherJob: true})
		}
		required, ok := jobs[entry.Job]
		if !ok {
			report(fmt.Sprintf("requires[%d].job %q is not a job in this repository", i, entry.Job))
			continue
		}
		checkRequiredTarget(i, entry, required, inv, report)
	}
	return problems.Sorted()
}

// RequiresTriggerWarnings lists, as warnings, the new-version triggers of job
// that will normally be refused by a requires entry: the trigger starts runs
// in one fixed environment, the entry applies to it and asks for a run of the
// same version elsewhere, and a version that has only just appeared cannot
// have run there yet. A webhook trigger is left out because its caller names
// the version, which may well have run already, and so is an entry without
// same_version, which any recent run satisfies.
func RequiresTriggerWarnings(job Job, inv Inventory) Problems {
	var warnings Problems
	for _, trigger := range job.Triggers {
		if trigger.On != TriggerNewVersion {
			continue
		}
		environment, ok := inventoryEnvironment(inv, trigger.Environment)
		if !ok {
			continue
		}
		for _, index := range job.RequiresFor(environment.Label) {
			entry := job.Requires[index]
			if !entry.SameVersion {
				continue
			}
			warnings = append(warnings, Problem{
				File: job.File, Line: trigger.Line, Warning: true,
				Message: fmt.Sprintf("trigger %s will be refused until %s has run in %s (requires)", trigger.Name, entry.Job, entry.Target()),
			})
		}
	}
	return warnings
}
