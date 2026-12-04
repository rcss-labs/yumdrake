package main

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	gh, err := newDemoGitHub()
	if err != nil {
		t.Fatal(err)
	}
	handler := gh.Handler()
	if body, found := platformFile(t, handler, "services/site.yaml"); found {
		t.Fatalf("the platform repository is served before seeding replaced the stand-ins:\n%s", body)
	}
	stack := &frontendStack{DistributionIDs: map[string]string{"dev": "EREALDEV", "qa": "EREALQA", "prod": "EREALPROD"}}
	if err := publishPlatform(gh, demoDir, stack); err != nil {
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
