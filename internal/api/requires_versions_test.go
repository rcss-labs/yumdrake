package api

import (
	"encoding/json"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

// listingWithApi is a job listing with one group that lists two tags of the
// service api, so a verdict can apply to one tag and not the other.
func listingWithApi() versions.JobVersions {
	return versions.JobVersions{Groups: map[string]versions.GroupVersions{
		"backends": {Services: map[string][]versions.Version{
			"api": {{Tag: "1.4.2"}, {Tag: "1.4.3"}},
		}},
	}}
}

func TestListedTagsByServiceAcrossGroups(t *testing.T) {
	result := versions.JobVersions{Groups: map[string]versions.GroupVersions{
		"backends": {Services: map[string][]versions.Version{"api": {{Tag: "1.4.2"}}}},
		"workers":  {Services: map[string][]versions.Version{"api": {{Tag: "1.4.3"}}, "jobs": {{Tag: "2.0.0"}}}},
	}}

	tags := listedTags(result)

	if got := tags["api"]; len(got) != 2 {
		t.Fatalf("api tags = %v, want both listed tags", got)
	}
	if got := tags["jobs"]; len(got) != 1 || got[0] != "2.0.0" {
		t.Fatalf("jobs tags = %v, want [2.0.0]", got)
	}
}

func TestAnnotateVersionsNotesAlwaysPresent(t *testing.T) {
	response := annotateVersions(listingWithApi(), engine.RequiresAnnotation{})

	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["requires_notes"]) != "[]" {
		t.Fatalf("requires_notes = %s, want []", fields["requires_notes"])
	}
}

func TestAnnotateVersionsSetsVerdicts(t *testing.T) {
	ann := engine.RequiresAnnotation{
		Notes: []string{"Only versions that deploy-backends finished in staging can run here."},
		Verdicts: map[string]map[string]versions.RequiresVerdict{
			"api": {
				"1.4.2": {OK: false, Reason: "no run of deploy-backends in staging has deployed it"},
				"1.4.3": {OK: true},
			},
		},
	}

	response := annotateVersions(listingWithApi(), ann)

	if len(response.RequiresNotes) != 1 || response.RequiresNotes[0] != ann.Notes[0] {
		t.Fatalf("requires_notes = %v, want the annotation's notes", response.RequiresNotes)
	}
	services := response.Groups["backends"].Services["api"]
	if services[0].Requires == nil || services[0].Requires.OK || services[0].Requires.Reason != "no run of deploy-backends in staging has deployed it" {
		t.Fatalf("1.4.2 requires = %+v, want the refusal", services[0].Requires)
	}
	if services[1].Requires == nil || !services[1].Requires.OK {
		t.Fatalf("1.4.3 requires = %+v, want ok", services[1].Requires)
	}
}

func TestAnnotateVersionsDoesNotMutate(t *testing.T) {
	result := listingWithApi()
	ann := engine.RequiresAnnotation{Verdicts: map[string]map[string]versions.RequiresVerdict{
		"api": {"1.4.2": {OK: false, Reason: "refused"}},
	}}

	withVerdicts := annotateVersions(result, ann)
	if withVerdicts.Groups["backends"].Services["api"][0].Requires == nil {
		t.Fatal("the first answer should carry the verdict")
	}

	for _, version := range result.Groups["backends"].Services["api"] {
		if version.Requires != nil {
			t.Fatalf("the listing it was given gained a verdict on %s", version.Tag)
		}
	}

	withoutVerdicts := annotateVersions(result, engine.RequiresAnnotation{})
	for _, version := range withoutVerdicts.Groups["backends"].Services["api"] {
		if version.Requires != nil {
			t.Fatalf("a later answer for the same listing shows a verdict on %s", version.Tag)
		}
	}
}
