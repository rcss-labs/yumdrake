package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// The web app reads which groups need a version from the API and never from
// its own list of step actions.
func TestJobDefinitionViewMarksGroupsThatNeedAVersion(t *testing.T) {
	job := spec.Job{
		ID: "operate",
		Groups: []spec.Group{
			{ID: "deploy", Services: []string{"api"}},
			{ID: "ops", Services: []string{"api", "web"}},
		},
		Steps: []spec.Step{
			{Name: "roll", Use: "ecs-deploy", Group: "deploy"},
			{Name: "check", Use: "verify", Group: "ops", StableFor: 45 * time.Second},
			{Name: "start", Use: "ecs-resume", Group: "ops", Count: 3, Timeout: 20 * time.Minute},
		},
	}
	stored, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jobDefinitionView(stored)
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		ID     string `json:"id"`
		Groups []struct {
			ID           string   `json:"id"`
			Services     []string `json:"services"`
			NeedsVersion *bool    `json:"needs_version"`
		} `json:"groups"`
		Steps []struct {
			Name      string `json:"name"`
			Timeout   int64  `json:"timeout"`
			StableFor int64  `json:"stable_for"`
			Count     int    `json:"count"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Groups) != 2 || view.Groups[0].NeedsVersion == nil || view.Groups[1].NeedsVersion == nil {
		t.Fatalf("groups = %+v, want needs_version on every group", view.Groups)
	}
	if !*view.Groups[0].NeedsVersion || *view.Groups[1].NeedsVersion {
		t.Errorf("needs_version = %v, %v, want true for the deploy group and false for the version-less one",
			*view.Groups[0].NeedsVersion, *view.Groups[1].NeedsVersion)
	}
	if len(view.Groups[1].Services) != 2 {
		t.Errorf("the group lost its services: %+v", view.Groups[1])
	}
	check, start := view.Steps[1], view.Steps[2]
	if check.StableFor != int64(45*time.Second) || start.Count != 3 || start.Timeout != int64(20*time.Minute) {
		t.Errorf("steps = %+v", view.Steps)
	}
}

func TestJobDefinitionViewKeepsNullForAJobWithoutADefinition(t *testing.T) {
	for _, raw := range []json.RawMessage{nil, json.RawMessage("null")} {
		got, err := jobDefinitionView(raw)
		if err != nil || (len(got) != 0 && string(got) != "null") {
			t.Errorf("jobDefinitionView(%q) = %q, %v", raw, got, err)
		}
	}
}
