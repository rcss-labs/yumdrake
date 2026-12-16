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

// The plan tells a chosen config branch from one that follows the version.
func TestPlanConfigSaysWhenTheBranchWasChosen(t *testing.T) {
	m := manifest.Manifest{Services: []manifest.Service{{Name: "web", Config: []manifest.ConfigItem{
		{Kind: "env", Name: "a.env", Branch: "hotfix", Commit: "abc", BranchChosen: true},
		{Kind: "env", Name: "b.env", Branch: "1.0.0", Commit: "def"},
	}}}}
	raw, err := json.Marshal(planOf(m).Services[0].Config)
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got[0]["branch_chosen"] != true {
		t.Errorf("chosen item = %v, want branch_chosen true", got[0])
	}
	if _, present := got[1]["branch_chosen"]; present {
		t.Errorf("derived item = %v, want no branch_chosen", got[1])
	}
}
