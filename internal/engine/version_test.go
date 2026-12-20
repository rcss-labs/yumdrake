package engine

import (
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestBuildRejectsAVersionThatIsNotValidForTheService(t *testing.T) {
	for _, bad := range []string{"1.0/", "../x", "1.0.0/../x", `1.0.0\x`, "..", ".", "1.0.0\n", "1.0", "latest", "1.0.0 "} {
		t.Run("group "+bad, func(t *testing.T) {
			job, inv := fixture()
			_, problems := Build(job, inv, "staging", Selection{"workers": {Version: bad, Services: map[string]string{"w1": ""}}})
			want := "is not a valid version"
			if strings.Contains(bad, "/") {
				want = `holds "/", which only a service whose versions come from a GitHub repository`
			}
			if got := problemMessages(problems); !strings.Contains(got, `service "w1": version `) || !strings.Contains(got, want) {
				t.Errorf("version %q: problems = %q, want %q", bad, got, want)
			}
		})
		t.Run("service "+bad, func(t *testing.T) {
			want := "is not a valid version"
			if strings.Contains(bad, "/") {
				want = `holds "/"`
			}
			job, inv := fixture()
			_, problems := Build(job, inv, "staging", Selection{"workers": {Version: "2.0.0", Services: map[string]string{"w1": bad}}})
			if got := problemMessages(problems); !strings.Contains(got, want) {
				t.Errorf("override %q: problems = %q", bad, got)
			}
		})
	}
}

func TestBuildAcceptsNormalVersionsAndUsesTheServicesOwnPattern(t *testing.T) {
	job, inv := fixture()
	for _, good := range []string{"1.0.0", "v1.2.3", "2.0.0-rc.1"} {
		if _, problems := Build(job, inv, "staging", Selection{"workers": {Version: good, Services: map[string]string{"w1": ""}}}); len(problems) > 0 {
			t.Errorf("version %q refused: %v", good, problems)
		}
	}
	w1 := inv.Services["w1"]
	w1.Versions = spec.VersionRule{Pattern: `^build-\d+$`}
	inv.Services["w1"] = w1
	if _, problems := Build(job, inv, "staging", Selection{"workers": {Version: "build-7", Services: map[string]string{"w1": ""}}}); len(problems) > 0 {
		t.Errorf("a version of the service's own pattern was refused: %v", problems)
	}
	_, problems := Build(job, inv, "staging", Selection{"workers": {Version: "1.0.0", Services: map[string]string{"w1": ""}}})
	if got := problemMessages(problems); got != `service "w1": version "1.0.0" is not a valid version (it must match ^build-\d+$)` {
		t.Errorf("problems = %q", got)
	}
}
