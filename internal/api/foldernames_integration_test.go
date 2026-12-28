//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func (f *runFixture) addJobInFolderNamed(id, path, folder string) int64 {
	f.t.Helper()
	ctx := context.Background()
	job := spec.Job{ID: id, Title: id, Folder: folder, Labels: []string{"dev"}}
	source, err := store.CreateJobSource(ctx, f.pool, store.JobSource{FolderID: f.folderID, Repo: "acme/jobs", Branch: "main", Path: path})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := store.SaveJobGood(ctx, f.pool, source.ID, mustMarshal(f.t, job), "", job.ID, job.Title, "jc1", time.Now()); err != nil {
		f.t.Fatal(err)
	}
	if err := store.SaveJobProblems(ctx, f.pool, source.ID, nil, "jc1", true, time.Now()); err != nil {
		f.t.Fatal(err)
	}
	return source.ID
}

// Job files that spell their folder differently show a warning on the job
// detail that names the folder, the spellings and the files; the job stays
// runnable and the warning is not counted as a problem.
func TestJobDetailWarnsWhenJobFilesSpellTheFolderDifferently(t *testing.T) {
	f := newRunFixture(t)
	first := f.addJobInFolderNamed("one", "one.yaml", "services")
	second := f.addJobInFolderNamed("two", "two.yaml", "Services")

	for _, id := range []int64{first, second} {
		job := f.mustDo("GET", fmt.Sprintf("/api/v1/jobs/%d", id), nil, http.StatusOK)
		problems, _ := job["problems"].([]any)
		if len(problems) != 1 {
			t.Fatalf("job %d problems = %v, want one warning", id, problems)
		}
		problem := problems[0].(map[string]any)
		message, _ := problem["message"].(string)
		for _, want := range []string{"services", "Services", "one.yaml", "two.yaml"} {
			if !strings.Contains(message, want) {
				t.Errorf("warning %q does not mention %q", message, want)
			}
		}
		if problem["warning"] != true || job["problem_count"] != float64(0) || job["runnable"] != true {
			t.Errorf("job %d: warning %v, problem_count %v, runnable %v; want a warning that is not counted on a runnable job",
				id, problem["warning"], job["problem_count"], job["runnable"])
		}
	}
}
