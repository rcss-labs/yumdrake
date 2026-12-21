//go:build integration

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

type fakeCommitLister struct {
	commits []github.Commit
	err     error
	asked   []string
}

func (l *fakeCommitLister) ListCommits(_ context.Context, repo, path, sha string, _ time.Time, _ int) ([]github.Commit, error) {
	l.asked = append(l.asked, repo+" "+path+" "+sha)
	return l.commits, l.err
}

// changedRun makes a dev run of the release job in the given state that pinned version of s1.
func (f *runFixture) changedRun(env, state, jobCommit, version string) int64 {
	f.t.Helper()
	id := f.newRun(f.jobID, env, "s1")
	label := "dev"
	if env == prodEnvironment {
		label = "prod"
	}
	f.storePlan(id, manifest.Manifest{
		RunID: id, Environment: env, Label: label,
		Services: []manifest.Service{{Name: "s1", Group: "g", Version: version, ImageDigest: "sha256:" + version}}, Checks: []manifest.Check{},
	})
	f.exec(`UPDATE runs SET state = $2, job_commit = $3, finished_at = now() WHERE id = $1`, id, state, jobCommit)
	return id
}

func TestRunChangesComparesWithTheLastSuccessfulRun(t *testing.T) {
	f := newRunFixture(t)
	lister := &fakeCommitLister{commits: []github.Commit{
		{SHA: "jc2", Author: "Ada", Date: time.Now(), Message: "Raise memory\n\nmore"},
		{SHA: "jc0", Author: "Bob", Date: time.Now(), Message: "the base commit itself"},
	}}
	f.deps.GitHubCommits = func(context.Context, string) (CommitLister, error) { return lister, nil }
	f.handler = New(f.deps)

	base := f.changedRun(devEnvironment, "succeeded", "jc0", "1.0")
	f.changedRun(devEnvironment, "failed", "jc1", "1.1")
	failed := f.changedRun(devEnvironment, "failed", "jc2", "1.2")

	code, body := f.get(f.adminToken, runPath(failed, "/changes"))
	if code != http.StatusOK {
		t.Fatalf("changes = %d %v", code, body)
	}
	if got := int64(body["base_run_id"].(float64)); got != base || body["base_found"] != true {
		t.Fatalf("base = %v, want run %d: %v", body["base_run_id"], base, body)
	}
	between := body["runs_between"].(map[string]any)
	if between["count"] != float64(1) || between["failed"] != float64(1) {
		t.Errorf("runs_between = %v", between)
	}
	services := body["services"].([]any)
	if len(services) != 1 || services[0].(map[string]any)["version_from"] != "1.0" || services[0].(map[string]any)["version_to"] != "1.2" {
		t.Errorf("services = %v", services)
	}
	job := body["job"].(map[string]any)
	commits := job["commits"].([]any)
	if job["commit_from"] != "jc0" || job["commit_to"] != "jc2" || len(commits) != 1 || commits[0].(map[string]any)["sha"] != "jc2" ||
		commits[0].(map[string]any)["message"] != "Raise memory" || job["commits_error"] != nil {
		t.Errorf("job = %v", job)
	}
	if want := "acme/jobs release.yaml jc2"; len(lister.asked) != 1 || lister.asked[0] != want {
		t.Errorf("commits asked for %v, want %q", lister.asked, want)
	}
	if people := body["people"].(map[string]any); people["run"].(map[string]any)["requested_by"] == "" {
		t.Errorf("people = %v", people)
	}
}

func TestRunChangesWithoutAGitHubConnectionStillAnswersAndSaysWhy(t *testing.T) {
	f := newRunFixture(t)
	f.changedRun(devEnvironment, "succeeded", "jc0", "1.0")
	failed := f.changedRun(devEnvironment, "failed", "jc1", "1.1")
	code, body := f.get(f.adminToken, runPath(failed, "/changes"))
	job, _ := body["job"].(map[string]any)
	if code != http.StatusOK || job["commits_error"] == nil || len(body["services"].([]any)) != 1 {
		t.Fatalf("changes = %d %v", code, body)
	}

	f.deps.GitHubCommits = func(context.Context, string) (CommitLister, error) {
		return &fakeCommitLister{err: errors.New("boom secret-token")}, nil
	}
	f.handler = New(f.deps)
	_, body = f.get(f.adminToken, runPath(failed, "/changes"))
	job, _ = body["job"].(map[string]any)
	if got := fmt.Sprint(job["commits_error"]); job["commits_error"] == nil || got == "" || strings.Contains(got, "secret-token") {
		t.Fatalf("commits_error = %q, want a fixed reason that does not repeat the provider's error", got)
	}
}

func TestRunChangesFindsNoBaseAndTakesAnExplicitOne(t *testing.T) {
	f := newRunFixture(t)
	only := f.changedRun(devEnvironment, "failed", "jc1", "1.1")
	code, body := f.get(f.adminToken, runPath(only, "/changes"))
	if code != http.StatusOK || body["base_found"] != false || body["base_note"] == nil || body["services"] != nil {
		t.Fatalf("no base = %d %v", code, body)
	}
	older := f.changedRun(devEnvironment, "cancelled", "jc0", "1.0")
	code, body = f.get(f.adminToken, runPath(only, fmt.Sprintf("/changes?since=%d", older)))
	if code != http.StatusOK || int64(body["base_run_id"].(float64)) != older || body["base_found"] != true {
		t.Fatalf("explicit base = %d %v", code, body)
	}
	for since, want := range map[string]int{"abc": http.StatusBadRequest, "999999": http.StatusNotFound, fmt.Sprint(only): http.StatusBadRequest} {
		if code, _ := f.get(f.adminToken, runPath(only, "/changes?since="+since)); code != want {
			t.Errorf("since=%s = %d, want %d", since, code, want)
		}
	}
}

func TestRunChangesForTheAssistantNeedsTheBaseRunToo(t *testing.T) {
	f := newRunFixture(t)
	devBase := f.changedRun(devEnvironment, "succeeded", "jc0", "1.0")
	devFailed := f.changedRun(devEnvironment, "failed", "jc1", "1.1")
	prodBase := f.changedRun(prodEnvironment, "succeeded", "jc0", "1.0")
	userID, _ := f.person("dev-only", store.Grant{Action: "use_assistant", Label: "dev"})
	token, _ := f.assistantTokenFor(userID, store.ProviderBedrock)

	if code, body := f.status(token, "GET", runPath(devFailed, "/changes")); code != http.StatusOK || int64(body["base_run_id"].(float64)) != devBase {
		t.Fatalf("dev changes = %d %v", code, body)
	}
	if code, _ := f.status(token, "GET", runPath(devFailed, fmt.Sprintf("/changes?since=%d", prodBase))); code != http.StatusForbidden {
		t.Errorf("a base run the person may not use the assistant on = %d, want 403", code)
	}
	f.setPolicy("none", "none")
	if code, body := f.status(token, "GET", runPath(devFailed, "/changes")); code != http.StatusForbidden {
		t.Errorf("a data policy that sends nothing = %d %v, want 403", code, body)
	}
}
