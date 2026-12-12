package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rcss-labs/yumdrake/test/awstest"
)

// A version reads its env files from the config branch named exactly like it (1.4.1, not v1.4.1), so the demo's
// config repository must serve a branch by that name for every version it deploys.
func TestDemoConfigRepositoryNamesBranchesExactlyLikeVersions(t *testing.T) {
	gh, err := newDemoGitHub(false)
	if err != nil {
		t.Fatal(err)
	}
	status := func(branch string) int {
		request := httptest.NewRequest(http.MethodGet, "/repos/"+demoConfigRepo+"/commits/"+branch, nil)
		request.Header.Set("Authorization", "Bearer "+demoGitHubToken)
		recorder := httptest.NewRecorder()
		gh.Handler().ServeHTTP(recorder, request)
		return recorder.Code
	}
	for _, version := range []string{awstest.RunningVersion, awstest.NewVersion, awstest.CrashVersion} {
		if got := status(version); got != http.StatusOK {
			t.Errorf("branch %s: GET commit = %d, want 200", version, got)
		}
		if got := status("v" + version); got != http.StatusNotFound {
			t.Errorf("branch v%s: GET commit = %d, want 404", version, got)
		}
	}
}
