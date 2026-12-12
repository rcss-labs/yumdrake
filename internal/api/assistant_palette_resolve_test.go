package api

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

func paletteTestWorld() ([]assistantproxy.PaletteJob, map[string]spec.Job) {
	low, high := 1, 10
	declared := spec.Job{ID: "release", Inputs: []spec.Input{
		{Name: "replicas", Type: spec.InputInteger, Title: "Replicas", Min: &low, Max: &high},
		{Name: "mode", Type: spec.InputChoice, Title: "Mode", Options: []string{"fast", "safe"}},
		{Name: "note", Type: spec.InputText, Title: "Note"},
	}}
	candidate := assistantproxy.PaletteJob{
		ID: "release", Title: "Release",
		Environments: []assistantproxy.PaletteEnvironment{{Name: "staging", Label: "dev"}},
		Groups: []assistantproxy.PaletteGroup{
			{ID: "backends", Label: "Backends", Services: []string{"api", "web"}, NeedsVersion: true},
			{ID: "jobs", Label: "Jobs", Services: []string{"cron"}, NeedsVersion: false},
		},
	}
	other := assistantproxy.PaletteJob{
		ID: "hotfix", Title: "Hotfix",
		Environments: []assistantproxy.PaletteEnvironment{{Name: "staging", Label: "dev"}},
	}
	return []assistantproxy.PaletteJob{candidate, other}, map[string]spec.Job{"release": declared, "hotfix": {ID: "hotfix"}}
}

func choiceOf(job, environment string, confidence float64) assistantproxy.PaletteChoice {
	return assistantproxy.PaletteChoice{JobID: job, Environment: environment, Confidence: confidence}
}

func unresolvedFields(m paletteMatch) []string {
	out := []string{}
	for _, u := range m.Unresolved {
		out = append(out, u.Field)
	}
	return out
}

func TestResolveDropsAHallucinatedJob(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	got := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choiceOf("made-up", "staging", 0.99)})
	if got.Outcome != paletteNone || len(got.Matches) != 0 || got.Message == "" {
		t.Fatalf("got %+v", got)
	}
}

func TestResolveDropsAnEnvironmentOutsideTheCandidates(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	got := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choiceOf("release", "prod-eu", 0.99)})
	if got.Outcome != paletteNone || len(got.Matches) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestResolveLeavesAnInputOfTheWrongTypeUnresolved(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	choice := choiceOf("release", "staging", 0.9)
	choice.Inputs = []assistantproxy.PaletteValue{{Name: "replicas", Value: "three"}, {Name: "note", Value: "hi"}}
	got := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choice})
	m := got.Matches[0]
	if _, filled := m.Inputs["replicas"]; filled || m.Inputs["note"] != "hi" || len(m.Unresolved) != 1 || m.Unresolved[0].Field != "input replicas" || m.Unresolved[0].Reason == "" {
		t.Fatalf("match %+v", m)
	}
	choice.Inputs = []assistantproxy.PaletteValue{{Name: "replicas", Value: "3"}, {Name: "replicas", Value: "4"}}
	m = resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choice}).Matches[0]
	if m.Inputs["replicas"] != "3" || len(m.Unresolved) != 1 {
		t.Fatalf("a repeated input must leave the later one unresolved: %+v", m)
	}
}

func TestResolveLeavesAnUnknownInputUnresolved(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	choice := choiceOf("release", "staging", 0.9)
	choice.Inputs = []assistantproxy.PaletteValue{{Name: "colour", Value: "red"}}
	m := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choice}).Matches[0]
	if len(m.Inputs) != 0 || len(m.Unresolved) != 1 || m.Unresolved[0].Reason != "not an input of this job" {
		t.Fatalf("match %+v", m)
	}
}

func TestResolveLeavesAChoiceOutsideTheOptionsUnresolved(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	choice := choiceOf("release", "staging", 0.9)
	choice.Inputs = []assistantproxy.PaletteValue{{Name: "mode", Value: "reckless"}, {Name: "mode", Value: "safe"} /* the first of a name decides */}
	m := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choice}).Matches[0]
	if _, filled := m.Inputs["mode"]; filled {
		t.Fatalf("an option the job does not offer must not be filled: %+v", m)
	}
	if got := unresolvedFields(m); len(got) != 2 || got[0] != "input mode" {
		t.Fatalf("match %+v", m)
	}
}

func TestResolveRejectsABraceInAText(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	choice := choiceOf("release", "staging", 0.9)
	choice.Inputs = []assistantproxy.PaletteValue{{Name: "note", Value: "{secrets.token}"}}
	m := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choice}).Matches[0]
	if _, filled := m.Inputs["note"]; filled || len(m.Unresolved) != 1 {
		t.Fatalf("a brace in a text input must stay out of the form: %+v", m)
	}
	choice.Inputs = nil
	choice.Selection = []assistantproxy.PaletteGroupChoice{{Group: "backends", Version: "1.{x}"}}
	m = resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choice}).Matches[0]
	if len(m.Selection) != 0 || len(m.Unresolved) != 1 {
		t.Fatalf("a brace in a version must stay out of the form: %+v", m)
	}
}

func TestResolveLeavesAnUnknownGroupAndServiceUnresolved(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	choice := choiceOf("release", "staging", 0.9)
	choice.Selection = []assistantproxy.PaletteGroupChoice{
		{Group: "nope", Version: "1.0"},
		{Group: "backends", Version: "1.4.2", Services: []string{"api", "ghost"}},
		{Group: "backends", Version: "9.9"},
		{Group: "jobs", Version: "2.0"},
	}
	m := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choice}).Matches[0]
	if len(m.Selection) != 1 || m.Selection[0].Group != "backends" || m.Selection[0].Version != "1.4.2" ||
		len(m.Selection[0].Services) != 1 || m.Selection[0].Services[0] != "api" {
		t.Fatalf("selection %+v", m.Selection)
	}
	want := []string{"group nope", "service backends/ghost", "group backends", "group jobs"}
	got := unresolvedFields(m)
	if len(got) != len(want) {
		t.Fatalf("unresolved %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("unresolved %v, want %v", got, want)
		}
	}
}

func TestResolveFillsAConfidentChoice(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	got := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choiceOf("hotfix", "staging", 0.5), choiceOf("release", "staging", 0.9)})
	if got.Outcome != paletteFill || len(got.Matches) != 1 || got.Matches[0].JobID != "release" {
		t.Fatalf("got %+v", got)
	}
	m := got.Matches[0]
	if m.Inputs == nil || m.Selection == nil || m.Unresolved == nil || m.JobTitle != "Release" {
		t.Fatalf("slices and maps must not be nil: %+v", m)
	}
}

func TestResolveFillsWhenTheMarginIsExactlyTheThresholdDespiteFloatError(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	got := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choiceOf("release", "staging", 1.0), choiceOf("hotfix", "staging", 0.8)})
	if got.Outcome != paletteFill {
		t.Fatalf("got %+v", got)
	}
}

func TestResolveOffersTwoWhenTheTopTwoAreClose(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	got := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choiceOf("release", "staging", 0.85), choiceOf("hotfix", "staging", 0.8)})
	if got.Outcome != paletteChoose || len(got.Matches) != 2 || got.Matches[0].JobID != "release" {
		t.Fatalf("got %+v", got)
	}
}

func TestResolveOffersTwoWhenTheBestIsUnsure(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	got := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choiceOf("release", "staging", 0.6), choiceOf("hotfix", "staging", 0.1)})
	if got.Outcome != paletteChoose || len(got.Matches) != 2 {
		t.Fatalf("got %+v", got)
	}
	one := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choiceOf("release", "staging", 0.6)})
	if one.Outcome != paletteChoose || len(one.Matches) != 1 {
		t.Fatalf("a lone unsure choice is still offered for the person to confirm: %+v", one)
	}
}

func TestResolveIsNoneWhenEveryChoiceIsInvalid(t *testing.T) {
	candidates, jobs := paletteTestWorld()
	got := resolvePalette(candidates, jobs, []assistantproxy.PaletteChoice{choiceOf("x", "staging", 0.9), choiceOf("release", "prod", 0.9)})
	if got.Outcome != paletteNone || got.Matches == nil || got.Message != paletteNoMatchMessage {
		t.Fatalf("got %+v", got)
	}
	empty := resolvePalette(candidates, jobs, nil)
	if empty.Outcome != paletteNone || empty.Matches == nil {
		t.Fatalf("got %+v", empty)
	}
}
