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
	for name, tc := range map[string]struct {
		job   spec.Job
		check func(t *testing.T, raw json.RawMessage)
	}{
		"every group carries needs_version and the step durations": {
			job: spec.Job{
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
			},
			check: func(t *testing.T, raw json.RawMessage) {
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
			},
		},
		"the fields of the generic actions reach the view": {
			job: spec.Job{
				ID:     "site",
				Groups: []spec.Group{{ID: "pinned", Services: []string{"site"}}, {ID: "latest", Services: []string{"other"}}},
				Steps: []spec.Step{
					{Name: "pull", Use: "s3-action", Do: "get", Group: "pinned", From: "s3://b/{version}/x.zip", To: "in"},
					{Name: "clean", Use: "s3-action", Do: "delete", Group: "latest", Target: "s3://b/old/", MaxObjects: 5},
					{Name: "check", Use: "verify", Group: "latest", URL: "https://x.example.com", ExpectStatus: 204},
				},
			},
			check: func(t *testing.T, raw json.RawMessage) {
				var view struct {
					Groups []struct {
						ID           string `json:"id"`
						NeedsVersion bool   `json:"needs_version"`
					} `json:"groups"`
					Steps []map[string]any `json:"steps"`
				}
				if err := json.Unmarshal(raw, &view); err != nil {
					t.Fatal(err)
				}
				if !view.Groups[0].NeedsVersion || view.Groups[1].NeedsVersion {
					t.Errorf("groups = %+v, want only the {version} group to need a version", view.Groups)
				}
				if view.Steps[0]["do"] != "get" || view.Steps[0]["from"] != "s3://b/{version}/x.zip" || view.Steps[1]["max_objects"] != float64(5) || view.Steps[2]["url"] != "https://x.example.com" {
					t.Errorf("steps = %v", view.Steps)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			stored, err := json.Marshal(tc.job)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := jobDefinitionView(stored)
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, raw)
		})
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

func TestJobDefinitionViewKeepsWhereAnIncludedStepCameFrom(t *testing.T) {
	job := spec.Job{
		ID:       "operate",
		Groups:   []spec.Group{{ID: "deploy", Services: []string{"api"}}},
		Includes: []string{"jobs/shared/roll.yaml"},
		Steps: []spec.Step{
			{Name: "roll-roll", Use: "ecs-deploy", Group: "deploy", Include: &spec.StepInclude{File: "shared/roll.yaml", As: "roll", Step: "roll"}},
			{Name: "check", Use: "verify", Group: "deploy"},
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
		Includes []string `json:"includes"`
		Steps    []struct {
			Include *spec.StepInclude `json:"include"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Includes) != 1 || view.Steps[0].Include == nil || view.Steps[0].Include.As != "roll" || view.Steps[1].Include != nil {
		t.Fatalf("view = %+v", view)
	}
}
