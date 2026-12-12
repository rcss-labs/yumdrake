package api

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

const (
	paletteNoMatchMessage  = "Nothing you may start matches those words."
	maxPaletteVersionRunes = 128
)

// resolvePalette turns the model's ranked choices into what the palette shows.
// Nothing the model says is trusted: a choice names a job and environment among
// the candidates or it is dropped, and a value is filled in only when the
// job's own rules accept it; the rest goes to Unresolved. jobs holds the
// declaration of each candidate by its id.
func resolvePalette(candidates []assistantproxy.PaletteJob, jobs map[string]spec.Job, choices []assistantproxy.PaletteChoice) paletteAskResponse {
	byID := make(map[string]assistantproxy.PaletteJob, len(candidates))
	for _, candidate := range candidates {
		byID[candidate.ID] = candidate
	}
	valid := []paletteMatch{}
	for _, choice := range choices {
		candidate, ok := byID[choice.JobID]
		if !ok || !hasEnvironment(candidate, choice.Environment) {
			continue
		}
		declared := jobs[candidate.ID]
		match := paletteMatch{
			JobID: candidate.ID, JobTitle: candidate.Title, Environment: choice.Environment,
			Inputs: map[string]string{}, Selection: []paletteGroupChoice{}, Unresolved: []paletteUnresolved{},
			Confidence: clampConfidence(choice.Confidence),
		}
		resolveInputs(&match, declared, choice.Inputs)
		resolveSelection(&match, candidate, choice.Selection)
		valid = append(valid, match)
	}
	sort.SliceStable(valid, func(i, j int) bool { return valid[i].Confidence > valid[j].Confidence })
	switch {
	case len(valid) == 0:
		return paletteAskResponse{Outcome: paletteNone, Message: paletteNoMatchMessage, Matches: []paletteMatch{}}
	case valid[0].Confidence >= paletteFillConfidence-confidenceTolerance && (len(valid) == 1 || valid[0].Confidence-valid[1].Confidence >= paletteFillMargin-confidenceTolerance):
		return paletteAskResponse{Outcome: paletteFill, Matches: valid[:1]}
	}
	return paletteAskResponse{Outcome: paletteChoose, Matches: valid[:min(len(valid), 2)]}
}

// confidenceTolerance absorbs float error in the threshold compares (1.0 - 0.8 is just under 0.2).
const confidenceTolerance = 1e-9

func hasEnvironment(candidate assistantproxy.PaletteJob, name string) bool {
	for _, environment := range candidate.Environments {
		if environment.Name == name {
			return true
		}
	}
	return false
}

func clampConfidence(c float64) float64 {
	switch {
	case c != c || c < 0: // NaN or negative
		return 0
	case c > 1:
		return 1
	}
	return c
}

func resolveInputs(match *paletteMatch, declared spec.Job, given []assistantproxy.PaletteValue) {
	seen := map[string]bool{}
	for _, value := range given {
		field := "input " + value.Name
		var input *spec.Input
		for i := range declared.Inputs {
			if declared.Inputs[i].Name == value.Name {
				input = &declared.Inputs[i]
				break
			}
		}
		switch {
		case input == nil:
			match.Unresolved = append(match.Unresolved, paletteUnresolved{Field: field, Value: value.Value, Reason: "not an input of this job"})
		case seen[value.Name]:
			match.Unresolved = append(match.Unresolved, paletteUnresolved{Field: field, Value: value.Value, Reason: "given more than once"})
		default:
			seen[value.Name] = true
			if problem := input.CheckValue(value.Value); problem != "" {
				match.Unresolved = append(match.Unresolved, paletteUnresolved{Field: field, Value: value.Value, Reason: problem})
				continue
			}
			match.Inputs[value.Name] = value.Value
		}
	}
}

func resolveSelection(match *paletteMatch, candidate assistantproxy.PaletteJob, given []assistantproxy.PaletteGroupChoice) {
	groups := make(map[string]assistantproxy.PaletteGroup, len(candidate.Groups))
	for _, group := range candidate.Groups {
		groups[group.ID] = group
	}
	seen := map[string]bool{}
	for _, choice := range given {
		field := "group " + choice.Group
		group, ok := groups[choice.Group]
		switch {
		case !ok:
			match.Unresolved = append(match.Unresolved, paletteUnresolved{Field: field, Value: choice.Version, Reason: "not a group of this job"})
			continue
		case seen[choice.Group]:
			match.Unresolved = append(match.Unresolved, paletteUnresolved{Field: field, Value: choice.Version, Reason: "given more than once"})
			continue
		}
		seen[choice.Group] = true
		version := choice.Version
		if version != "" && !group.NeedsVersion {
			match.Unresolved = append(match.Unresolved, paletteUnresolved{Field: field, Value: version, Reason: "this group does not take a version"})
			version = ""
		} else if reason := versionProblem(version); version != "" && reason != "" {
			match.Unresolved = append(match.Unresolved, paletteUnresolved{Field: field, Value: version, Reason: reason})
			version = ""
		}
		services := []string{}
		for _, name := range choice.Services {
			if !slices.Contains(group.Services, name) {
				match.Unresolved = append(match.Unresolved, paletteUnresolved{Field: fmt.Sprintf("service %s/%s", choice.Group, name), Value: name, Reason: "not a service of this group"})
				continue
			}
			if !slices.Contains(services, name) {
				services = append(services, name)
			}
		}
		if version == "" && len(services) == 0 {
			continue
		}
		match.Selection = append(match.Selection, paletteGroupChoice{Group: choice.Group, Version: version, Services: services})
	}
}

// versionProblem is why text cannot be a version, or "".
func versionProblem(version string) string {
	switch {
	case utf8.RuneCountInString(version) > maxPaletteVersionRunes:
		return "the version is too long"
	case strings.ContainsAny(version, "{}"):
		return "the version has braces"
	case strings.IndexFunc(version, unicode.IsControl) >= 0:
		return "the version has control characters"
	}
	return ""
}
