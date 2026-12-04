package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// platformFile reads one file of the platform repository's main branch through the fake GitHub's API, as the
// orchestrator does; found is false when the repository or the file is not served.
func platformFile(t *testing.T, handler http.Handler, path string) (body string, found bool) {
	t.Helper()
	get := func(url string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, url, nil)
		request.Header.Set("Authorization", "Bearer "+demoGitHubToken)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}
	head := get("/repos/" + demoRepo + "/commits/" + demoBranch) // the commit the branch points at, then its file
	if head.Code == http.StatusNotFound {
		return "", false
	}
	var commit struct{ SHA string }
	if err := json.Unmarshal(head.Body.Bytes(), &commit); err != nil || head.Code != http.StatusOK {
		t.Fatalf("GET commit = %d, %s (%v)", head.Code, head.Body, err)
	}
	file := get("/repos/" + demoRepo + "/contents/" + path + "?ref=" + commit.SHA)
	if file.Code == http.StatusNotFound {
		return "", false
	}
	var reply struct{ Content string }
	if err := json.Unmarshal(file.Body.Bytes(), &reply); err != nil || file.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, %s (%v)", path, file.Code, file.Body, err)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(reply.Content, "\n", ""))
	if err != nil {
		t.Fatal(err)
	}
	return string(decoded), true
}

// An orchestrator that is already polling reads a commit once, so it must never be given the platform files while
// they still name the distributions by their stand-in ids.
func TestThePlatformFilesAreServedOnlyOnceTheStandInsAreReplaced(t *testing.T) {
	gh, err := newDemoGitHub(false)
	if err != nil {
		t.Fatal(err)
	}
	handler := gh.Handler()
	if body, found := platformFile(t, handler, "services/site.yaml"); found {
		t.Fatalf("the platform repository is served before seeding replaced the stand-ins:\n%s", body)
	}
	stack := &frontendStack{DistributionIDs: map[string]string{"dev": "EREALDEV", "qa": "EREALQA", "prod": "EREALPROD"}}
	if err := publishPlatform(gh, demoDir, stack, false); err != nil {
		t.Fatal(err)
	}
	body, found := platformFile(t, handler, "services/site.yaml")
	if !found {
		t.Fatal("the platform repository is not served after publishPlatform")
	}
	for _, id := range stack.DistributionIDs {
		if !strings.Contains(body, id) {
			t.Errorf("site.yaml lacks the emulator's distribution id %s:\n%s", id, body)
		}
	}
	for _, env := range []string{"dev", "qa", "prod"} {
		if strings.Contains(body, distributionStandIn(env)) {
			t.Errorf("site.yaml still holds the stand-in id %s:\n%s", distributionStandIn(env), body)
		}
	}
}

// The emulator generates the ids of its default subnet and security group, and the runner is told them through a
// file the seeder writes once they are known.
// The file is sourced by the runner's shell, so an id that is not a plain subnet or group id must never reach it.
func TestTheRunCodeSettingsRefuseIDsThatAreNotPlainIDs(t *testing.T) {
	for name, stack := range map[string]*frontendStack{
		"a subnet with a command":     {Subnet: "subnet-0abc; rm -rf /", SecurityGroup: "sg-0def"},
		"a group with a substitution": {Subnet: "subnet-0abc", SecurityGroup: "sg-$(id)"},
		"a subnet that is empty":      {Subnet: "", SecurityGroup: "sg-0def"},
		"a group named like a subnet": {Subnet: "subnet-0abc", SecurityGroup: "subnet-0def"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "run-code.env")
			err := writeRunCodeSettings(path, stack)
			if err == nil || !strings.Contains(err.Error(), "run-code") {
				t.Fatalf("err = %v, want one that says which setting is not an id", err)
			}
			if _, statErr := os.Stat(path); statErr == nil {
				t.Error("a file was written")
			}
		})
	}
}

func TestTheRunCodeSettingsFileNamesTheGeneratedIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run-code.env")
	if err := writeRunCodeSettings(path, &frontendStack{Subnet: "subnet-0abc", SecurityGroup: "sg-0def"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path) //nolint:gosec // a file of this test's own temporary directory
	if err != nil {
		t.Fatal(err)
	}
	want := "YUMDRAKE_RUN_CODE_SUBNETS=subnet-0abc\nYUMDRAKE_RUN_CODE_SECURITY_GROUPS=sg-0def\n"
	if string(got) != want {
		t.Errorf("file = %q, want %q", got, want)
	}
	if leftover, _ := filepath.Glob(path + ".tmp"); len(leftover) > 0 {
		t.Errorf("a temporary file is left: %v", leftover)
	}
}

// The ordinary demo is exactly what main serves: the feature-test material (the jobs, the services batch and toolbox,
// the sample app repository and the files that must be refused) is published only when the features overlay asks.
func TestTheFeatureMaterialIsPublishedOnlyWhenAsked(t *testing.T) {
	stack := &frontendStack{DistributionIDs: map[string]string{"dev": "EREALDEV", "qa": "EREALQA", "prod": "EREALPROD"}, EdgeDistributionID: "EREALEDGE"}
	featureFiles := []string{"jobs/features/parent.yaml", "services/batch.yaml", "services/toolbox.yaml", "invalid/inv-run-job-self.yaml", "expected-valid/run-job-output-read.yaml"}
	for _, withFeatures := range []bool{false, true} {
		gh, err := newDemoGitHub(withFeatures)
		if err != nil {
			t.Fatal(err)
		}
		if err := publishPlatform(gh, demoDir, stack, withFeatures); err != nil {
			t.Fatal(err)
		}
		handler := gh.Handler()
		for _, path := range featureFiles {
			_, found := platformFile(t, handler, path)
			if found != withFeatures {
				t.Errorf("features=%v: %s published = %v, want %v", withFeatures, path, found, withFeatures)
			}
		}
		if _, found := platformFile(t, handler, "jobs/deploy-site.yaml"); !found {
			t.Errorf("features=%v: the ordinary jobs are not published", withFeatures)
		}
		request := httptest.NewRequest(http.MethodGet, "/repos/"+demoAppRepo+"/commits/main", nil)
		request.Header.Set("Authorization", "Bearer "+demoGitHubToken)
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		appServed := recorder.Code == http.StatusOK
		if appServed != withFeatures {
			t.Errorf("features=%v: the sample app repository served = %v, want %v", withFeatures, appServed, withFeatures)
		}
	}
}

// Without the overlay the folder list is main's, and the seeding touches none of the feature resources.
func TestTheFeatureJobsAreRegisteredOnlyWhenAsked(t *testing.T) {
	plain := foldersFor(false)
	for _, folder := range plain {
		if folder.name == "Feature tests" {
			t.Errorf("the ordinary demo has the folder %q", folder.name)
		}
		for _, path := range folder.jobs {
			if strings.Contains(path, "features/") {
				t.Errorf("the ordinary demo registers %s", path)
			}
		}
	}
	if len(plain) != 3 {
		t.Errorf("folders = %d, want main's 3", len(plain))
	}
	if !slices.ContainsFunc(foldersFor(true), func(f demoFolder) bool { return f.name == "Feature tests" && len(f.jobs) == len(featureJobs) }) {
		t.Error("the features overlay does not register the Feature tests folder")
	}
	if demoCommit(false) == demoCommit(true) {
		t.Error("the commit id is the same with and without the feature material: a demo already running would not read the other files")
	}
	if got, want := demoCommit(false), "1111111111111111111111111111111111111113"; got != want {
		t.Errorf("the ordinary demo's commit = %s, want main's %s", got, want)
	}
}

func TestTheFeatureSettingComesFromTheEnvironment(t *testing.T) {
	if featuresRequested(func(string) string { return "" }) {
		t.Error("features requested with the variable unset")
	}
	if !featuresRequested(func(name string) string {
		if name == featuresEnv {
			return "1"
		}
		return ""
	}) {
		t.Error("features not requested with the variable set")
	}
}
