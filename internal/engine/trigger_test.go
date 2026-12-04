package engine

import (
	"reflect"
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

func TestStepLook(t *testing.T) {
	cases := []struct {
		name      string
		baseline  []string
		first     bool
		pending   string
		eligible  []string
		wantNext  string
		wantSkips []string
	}{
		{"the first look records and starts nothing", nil, true, "", []string{"1.0.2", "1.0.1"}, "", nil},
		{"nothing new", []string{"1.0.1"}, false, "", []string{"1.0.1"}, "", nil},
		{"one new version waits", []string{"1.0.1"}, false, "", []string{"1.0.2", "1.0.1"}, "1.0.2", nil},
		{"a flood makes one pending, the rest skipped", []string{"1.0.1"}, false, "", []string{"1.0.4", "1.0.3", "1.0.2", "1.0.1"}, "1.0.4", []string{"1.0.3", "1.0.2"}},
		{"a newer version replaces the waiting one", []string{"1.0.1", "1.0.2"}, false, "1.0.2", []string{"1.0.3", "1.0.2", "1.0.1"}, "1.0.3", []string{"1.0.2"}},
		{"a waiting version stays", []string{"1.0.2"}, false, "1.0.2", []string{"1.0.2"}, "1.0.2", nil},
		{"a version that left the list is not new when it returns", []string{"1.0.1", "1.0.0"}, false, "", []string{"1.0.1", "1.0.0"}, "", nil},
		{"a hotfix that sorts older than a version already seen starts nothing", []string{"1.3.0", "1.2.0"}, false, "", []string{"1.3.0", "1.2.1", "1.2.0"}, "", []string{"1.2.1"}},
		{"a waiting version stays when only an older one appears", []string{"1.3.0", "1.2.0"}, false, "1.3.0", []string{"1.3.0", "1.2.1", "1.2.0"}, "1.3.0", []string{"1.2.1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stepLook(tc.baseline, tc.first, tc.pending, tc.eligible)
			if got.Pending != tc.wantNext {
				t.Errorf("pending = %q, want %q", got.Pending, tc.wantNext)
			}
			var skipped []string
			for _, s := range got.Skipped {
				skipped = append(skipped, s.Version)
			}
			if !reflect.DeepEqual(skipped, tc.wantSkips) {
				t.Errorf("skipped = %v, want %v", skipped, tc.wantSkips)
			}
			for _, v := range tc.eligible {
				found := false
				for _, b := range got.Baseline {
					found = found || b == v
				}
				if !found {
					t.Errorf("baseline %v lacks %s: everything seen must be remembered, or it would fire again", got.Baseline, v)
				}
			}
		})
	}
}

func TestStepLookKeepsTheBaselineBounded(t *testing.T) {
	var baseline []string
	for i := 0; i < maxBaseline+50; i++ {
		baseline = append(baseline, "v"+string(rune('a'+i%26))+string(rune('a'+i/26%26))+string(rune('a'+i/676)))
	}
	got := stepLook(baseline, false, "", []string{"new"})
	if len(got.Baseline) != maxBaseline || got.Baseline[0] != "new" {
		t.Errorf("baseline has %d entries, first %q", len(got.Baseline), got.Baseline[0])
	}
}

func TestEligibleVersionsNeedEveryServiceAndTheMatch(t *testing.T) {
	trigger := spec.Trigger{Group: "g", Match: `1\.\d+\.\d+`}
	listed := versions.JobVersions{Groups: map[string]versions.GroupVersions{"g": {
		Common: []string{"2.0.0", "1.0.2", "1.0.1"}, Unavailable: map[string]string{}}}}
	got, problem := eligibleVersions(trigger, listed)
	if problem != "" || !reflect.DeepEqual(got, []string{"1.0.2", "1.0.1"}) {
		t.Errorf("eligible = %v, %q; want the whole-version matches only", got, problem)
	}
	listed.Groups["g"] = versions.GroupVersions{Unavailable: map[string]string{"api": "AccessDenied"}}
	if _, problem := eligibleVersions(trigger, listed); problem != "the versions of api could not be listed: AccessDenied" {
		t.Errorf("problem = %q", problem)
	}
	trigger.Match = "1"
	listed.Groups["g"] = versions.GroupVersions{Common: []string{"1", "11"}, Unavailable: map[string]string{}}
	if got, _ := eligibleVersions(trigger, listed); !reflect.DeepEqual(got, []string{"1"}) {
		t.Errorf("match must cover the whole version, got %v", got)
	}
}

func TestAVersionOlderThanTheNewestIsNotStartedAndSaysSo(t *testing.T) {
	got := stepLook([]string{"1.3.0", "1.2.0"}, false, "", []string{"1.3.0", "1.2.1", "1.2.0"})
	want := []skippedVersion{{"1.2.1", "not started: 1.2.1 is older than 1.3.0"}}
	if !reflect.DeepEqual(got.Skipped, want) {
		t.Errorf("skipped = %v, want %v", got.Skipped, want)
	}
	if !slices.Contains(got.Baseline, "1.2.1") {
		t.Errorf("baseline %v must know 1.2.1, or it would be looked at again", got.Baseline)
	}
}
