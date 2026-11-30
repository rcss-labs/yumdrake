package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// The web app and the CLI read not_restored as the reason text.
func TestPlanConfigNotRestoredIsAStringOmittedWhenEmpty(t *testing.T) {
	with, err := json.Marshal(planConfigView{Name: "app.env", NotRestored: "config copy expired"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(with), `"not_restored":"config copy expired"`) {
		t.Errorf("view = %s, want not_restored as the reason", with)
	}
	without, _ := json.Marshal(planConfigView{Name: "app.env"})
	if strings.Contains(string(without), "not_restored") {
		t.Errorf("view = %s, want not_restored omitted when empty", without)
	}
}

// Manifests stored before key names were filtered must stop showing names that
// look like values, and say how many were left out.
func TestPlanViewFiltersNamesInStoredManifests(t *testing.T) {
	encodedName := "dGhpc0lzTm90QVJlYWxTZWNyZXRCdXRMb29rc0xpa2VPbmU"
	stored := manifest.Manifest{Services: []manifest.Service{{Config: []manifest.ConfigItem{{
		Kind: "env", Name: "app.env", Change: "changed",
		Keys: &manifest.KeyDiff{Added: []string{"OK_NAME", encodedName}, Changed: []string{"OTHER"}, Hidden: 1},
	}}}}}
	raw, err := json.Marshal(planOf(stored))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), encodedName) {
		t.Fatalf("plan shows a name that looks like a value: %s", raw)
	}
	for _, want := range []string{`"added":["OK_NAME"]`, `"changed":["OTHER"]`, `"removed":[]`, `"hidden":2`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("plan = %s, want it to contain %s", raw, want)
		}
	}
	clean := stored
	clean.Services = []manifest.Service{{Config: []manifest.ConfigItem{{Kind: "env", Keys: &manifest.KeyDiff{Added: []string{"A"}}}}}}
	rawClean, _ := json.Marshal(planOf(clean))
	if strings.Contains(string(rawClean), "hidden") {
		t.Errorf("hidden must be omitted when zero: %s", rawClean)
	}
}

// A service a shutdown or resume covers shows its task counts, scaling and saved
// state; a service nothing of the kind covers shows none of them.
func TestPlanViewShowsTheTaskStateOfShutdownAndResumeServices(t *testing.T) {
	three, two := int32(3), int32(2)
	inspected := manifest.Service{
		Name: "web", DesiredCount: &three, RunningCount: &two,
		Scaling:    &manifest.ScalingInfo{Exists: true, Min: 2, Max: 10, Suspended: true},
		SavedState: &manifest.SavedState{Count: 3, RunID: 1042, Scaling: &manifest.ScalingInfo{Exists: true, Min: 2, Max: 10}},
	}
	raw, err := json.Marshal(planOf(manifest.Manifest{Services: []manifest.Service{inspected, {Name: "api"}}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"desired_count":3`, `"running_count":2`,
		`"scaling":{"exists":true,"min":2,"max":10,"suspended":true}`,
		`"saved_state":{"count":3,"run_id":1042,"scaling":{"exists":true,"min":2,"max":10,"suspended":false}}`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("plan = %s, want it to contain %s", raw, want)
		}
	}
	var view planView
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	api := view.Services[1]
	if api.DesiredCount != nil || api.RunningCount != nil || api.Scaling != nil || api.SavedState != nil {
		t.Errorf("api = %+v: a service nothing inspected must show nothing", api)
	}
}
