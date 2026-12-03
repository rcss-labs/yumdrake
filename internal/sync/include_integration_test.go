//go:build integration

package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	gosync "sync"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

const (
	includeStepsPath = "jobs/shared/deploy-and-verify.yaml"
	includeJobPath   = "jobs/with-include.yaml"
)

func stepsFileText(healthPath string) []byte {
	return []byte(`apiVersion: yumdrake/v1
kind: Steps
params: [group]
steps:
  - name: deploy
    use: ecs-deploy
    group: "{param.group}"
  - name: verify
    use: verify
    group: "{param.group}"
    url: "https://{service}.{env}.example.com` + healthPath + `"
    needs: [deploy]
`)
}

// jobIncluding is the fixture job with its steps replaced by one include of
// the shared file and a step that needs the include.
func jobIncluding(t *testing.T, id, include string) []byte {
	t.Helper()
	text := string(fixture(t, "jobs/deploy-backend.yaml"))
	head, _, _ := strings.Cut(text, "\nsteps:\n")
	head = strings.Replace(head, "job: deploy-backend", "job: "+id, 1)
	return []byte(head + "\nsteps:\n" +
		"  - include: " + include + "\n    as: backend\n    with: { group: backends }\n" +
		"  - name: after\n    use: copy-config\n    group: backends\n    needs: [backend]\n")
}

func decodeStoredJob(t *testing.T, raw []byte) spec.Job {
	t.Helper()
	var job spec.Job
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatalf("decode stored job: %v", err)
	}
	return job
}

// includeHarness has the inventory, the shared file and two jobs including it, all at commit j1.
func includeHarness(t *testing.T) (*harness, int64, int64) {
	t.Helper()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	first := h.addJob(includeJobPath)
	second := h.addJob(jobPath2)
	h.src.put(jobsRepo, "j1", includeStepsPath, stepsFileText("/health"))
	h.src.put(jobsRepo, "j1", includeJobPath, jobIncluding(t, "with-include", "shared/deploy-and-verify.yaml"))
	h.src.put(jobsRepo, "j1", jobPath2, jobIncluding(t, "other-with-include", "shared/deploy-and-verify.yaml"))
	h.src.setHead(jobsRepo, "main", "j1")
	if err := h.syncAll(); err != nil {
		t.Fatalf("first SyncAll: %v", err)
	}
	return h, first, second
}

// pushCommit publishes a new commit with both jobs unchanged and the shared file as given
// (nil removes it).
func (h *harness) pushCommit(commit string, stepsFile []byte, include string) {
	h.src.put(jobsRepo, commit, includeJobPath, jobIncluding(h.t, "with-include", include))
	h.src.put(jobsRepo, commit, jobPath2, jobIncluding(h.t, "other-with-include", include))
	if stepsFile != nil {
		h.src.put(jobsRepo, commit, includeStepsPath, stepsFile)
	}
	h.src.setHead(jobsRepo, "main", commit)
}

func TestSyncStoresAJobWithAnIncludeExpandedAtTheJobsCommit(t *testing.T) {
	t.Parallel()
	h, id, _ := includeHarness(t)
	js := h.job(id)
	if !js.Runnable || js.Problems != nil || js.LastGoodCommit != "j1" {
		t.Fatalf("job not stored good: %+v", js)
	}
	stored := decodeStoredJob(t, js.LastGood)
	var names []string
	for _, step := range stored.Steps {
		names = append(names, step.Name)
	}
	if want := []string{"backend-deploy", "backend-verify", "after"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("stored steps = %v, want %v", names, want)
	}
	if want := []string{includeStepsPath}; !reflect.DeepEqual(stored.Includes, want) {
		t.Fatalf("Includes = %v, want %v", stored.Includes, want)
	}
	if got := stored.Steps[2].Needs; len(got) != 1 || got[0].Step != "backend-verify" {
		t.Fatalf("after needs %v, want backend-verify", got)
	}
}

func TestChangeOfOnlyTheStepsFileReadsEveryIncludingJobAgain(t *testing.T) {
	t.Parallel()
	h, first, second := includeHarness(t)

	var mu gosync.Mutex
	stepsReads := 0
	h.src.onRead = func(_, path string) {
		if path == includeStepsPath {
			mu.Lock()
			stepsReads++
			mu.Unlock()
		}
	}
	count := func() int { mu.Lock(); defer mu.Unlock(); return stepsReads }

	// Nothing new: no steps file is read at all.
	h.tick()
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	if count() != 0 {
		t.Fatalf("an unchanged head read the steps file %d times", count())
	}

	// A new commit that changes only the steps file: both jobs are read again.
	h.pushCommit("j2", stepsFileText("/ready"), "shared/deploy-and-verify.yaml")
	h.tick()
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	if count() != 2 {
		t.Fatalf("steps file reads = %d, want one per including job (2)", count())
	}
	for _, id := range []int64{first, second} {
		js := h.job(id)
		if js.LastGoodCommit != "j2" || !strings.Contains(string(js.LastGood), "/ready") {
			t.Fatalf("job %d not re-read at j2: commit %s", id, js.LastGoodCommit)
		}
	}

	// The change breaks the file: each job shows the problem and keeps its last good version.
	h.pushCommit("j3", []byte("apiVersion: yumdrake/v1\nkind: Steps\nsteps: [\n"), "shared/deploy-and-verify.yaml")
	h.tick()
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	for _, id := range []int64{first, second} {
		js := h.job(id)
		if js.ProblemsCommit != "j3" || !strings.Contains(problemsText(t, js.Problems), `include "shared/deploy-and-verify.yaml"`) {
			t.Fatalf("job %d: no include problem at j3: %+v", id, js)
		}
		if js.LastGoodCommit != "j2" || !js.Runnable || !strings.Contains(string(js.LastGood), "/ready") {
			t.Fatalf("job %d did not keep its last good version: commit %s runnable %v", id, js.LastGoodCommit, js.Runnable)
		}
	}

	// Fixing the file clears the problems.
	h.pushCommit("j4", stepsFileText("/live"), "shared/deploy-and-verify.yaml")
	h.tick()
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	for _, id := range []int64{first, second} {
		js := h.job(id)
		if js.Problems != nil || js.LastGoodCommit != "j4" || !strings.Contains(string(js.LastGood), "/live") {
			t.Fatalf("job %d not fixed at j4: %+v", id, js)
		}
	}
}

func TestMissingStepsFileIsAProblemOfTheJobAndKeepsItsLastGoodVersion(t *testing.T) {
	t.Parallel()
	h, id, _ := includeHarness(t)
	h.pushCommit("j2", nil, "shared/gone.yaml")
	h.tick()
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: a missing steps file is a problem of the job, not a source error: %v", err)
	}
	js := h.job(id)
	text := problemsText(t, js.Problems)
	if js.ProblemsCommit != "j2" || !strings.Contains(text, `include "shared/gone.yaml": the file does not exist`) {
		t.Fatalf("problems = %q at %s", text, js.ProblemsCommit)
	}
	if line := decodeProblems(t, js.Problems)[0].Line; line == 0 {
		t.Errorf("the problem has no line: want the include's line in the job file")
	}
	if js.LastGoodCommit != "j1" || !js.Runnable {
		t.Fatalf("last good changed or job not runnable: %s %v", js.LastGoodCommit, js.Runnable)
	}
}

func TestSourceErrorWhileReadingAStepsFileStoresNoProblems(t *testing.T) {
	t.Parallel()
	h, id, _ := includeHarness(t)
	boom := errors.New("github: 502 bad gateway")
	h.src.readErrs = map[string]error{includeStepsPath: boom}
	h.pushCommit("j2", stepsFileText("/ready"), "shared/deploy-and-verify.yaml")
	h.tick()
	if err := h.syncAll(); !errors.Is(err, boom) {
		t.Fatalf("SyncAll error = %v, want the source error", err)
	}
	js := h.job(id)
	if js.Problems != nil || js.LastGoodCommit != "j1" || !strings.Contains(js.SyncError, "502 bad gateway") {
		t.Fatalf("a failed read must store no problems and keep the job as it was: %+v", js)
	}

	// Once GitHub answers again the job is read at the head, which was not marked as seen.
	h.src.readErrs = nil
	h.tick()
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll after recovery: %v", err)
	}
	if js := h.job(id); js.LastGoodCommit != "j2" || js.SyncError != "" {
		t.Fatalf("job not read after recovery: %+v", js)
	}
}

func TestReadJobIDFollowsIncludes(t *testing.T) {
	t.Parallel()
	h, _, _ := includeHarness(t)
	id, _, problems, err := h.engine.ReadJobID(context.Background(), jobsRepo, "main", includeJobPath)
	if err != nil {
		t.Fatalf("ReadJobID: %v", err)
	}
	if id != "with-include" || len(problems) > 0 {
		t.Fatalf("id %q, problems %v", id, problems)
	}
}

func TestStepsFilePathThatIsNotAReadableFileIsAProblemNotASourceError(t *testing.T) {
	t.Parallel()
	h, id, _ := includeHarness(t)
	h.src.readErrs = map[string]error{
		"jobs/shared/folder.yaml": fmt.Errorf(`github: "jobs/shared/folder.yaml" is not a regular file: %w`, github.ErrNotRegularFile),
	}
	h.pushCommit("j2", nil, "shared/folder.yaml")
	h.tick()
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: a path that is not a readable file is a problem of the job, not a source error: %v", err)
	}
	js := h.job(id)
	if js.ProblemsCommit != "j2" || !strings.Contains(problemsText(t, js.Problems), `include "shared/folder.yaml": not a file that can be read (a folder, a submodule, or larger than 1 MiB)`) {
		t.Fatalf("problems = %q at %s", problemsText(t, js.Problems), js.ProblemsCommit)
	}
	if js.SyncError != "" || js.LastGoodCommit != "j1" || !js.Runnable {
		t.Fatalf("job %+v", js)
	}
	if c := h.connectionCheck("github", "acme"); c.LastErrorAt != nil {
		t.Fatalf("the GitHub connection was recorded as failing: %+v", c)
	}

	// Read again only when the head moves: the problem is stored against j2.
	before := h.job(id).CheckedAt
	h.tick()
	if err := h.syncAll(); err != nil {
		t.Fatalf("SyncAll: %v", err)
	}
	if after := h.job(id).CheckedAt; after == nil || before == nil || !after.After(*before) {
		t.Fatalf("an unchanged head must only be touched")
	}
}

func TestReadJobIDReportsAStepsFileThatIsNotAReadableFileAsAProblem(t *testing.T) {
	t.Parallel()
	h, _, _ := includeHarness(t)
	h.src.readErrs = map[string]error{"jobs/shared/folder.yaml": github.ErrNotRegularFile}
	h.pushCommit("j2", nil, "shared/folder.yaml")
	id, _, problems, err := h.engine.ReadJobID(context.Background(), jobsRepo, "main", includeJobPath)
	if err != nil {
		t.Fatalf("ReadJobID: %v", err)
	}
	if id != "with-include" || !strings.Contains(problems.Error(), "not a file that can be read") {
		t.Fatalf("id %q, problems %v", id, problems)
	}
}
