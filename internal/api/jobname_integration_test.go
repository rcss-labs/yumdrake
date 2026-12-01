//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// jobFileWithID is the shared fixture job file with another job id.
func jobFileWithID(t *testing.T, id string) []byte {
	t.Helper()
	return []byte(strings.Replace(string(fixture(t, "jobs/deploy-backend.yaml")), "job: deploy-backend", "job: "+id, 1))
}

func (h *harness) jobSourceCount() int {
	h.t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), "SELECT count(*) FROM job_sources").Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

func TestJobRoutesTakeTheTextIdOrTheNumber(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	first := h.registerJob()
	if first["job_id"] != "deploy-backend" {
		t.Fatalf("job_id = %v, want deploy-backend", first["job_id"])
	}
	row := int64(first["id"].(float64))

	byText := h.mustDo("GET", "/api/v1/jobs/deploy-backend", nil, http.StatusOK)
	if int64(byText["id"].(float64)) != row {
		t.Errorf("GET by text id found row %v, want %d", byText["id"], row)
	}
	byNumber := h.mustDo("GET", "/api/v1/jobs/"+strconv.FormatInt(row, 10), nil, http.StatusOK)
	if byNumber["job_id"] != "deploy-backend" {
		t.Errorf("GET by number found %v, want deploy-backend", byNumber["job_id"])
	}
	if got := h.mustDo("POST", "/api/v1/jobs/deploy-backend/sync", nil, http.StatusOK); got["job_id"] != "deploy-backend" {
		t.Errorf("sync by text id answered %v", got)
	}
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/jobs/deploy-backend/versions?environment=dev-02"},
		{"POST", "/api/v1/jobs/deploy-backend/runs"},
	} {
		if code, got := h.do(tc.method, tc.path, map[string]any{}); code == http.StatusNotFound {
			t.Errorf("%s %s = 404 %v, want the job to be found", tc.method, tc.path, got)
		}
	}
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/v1/jobs/no-such-job"},
		{"GET", "/api/v1/jobs/999"},
		{"POST", "/api/v1/jobs/no-such-job/sync"},
		{"GET", "/api/v1/jobs/no-such-job/versions?environment=dev-02"},
		{"POST", "/api/v1/jobs/no-such-job/runs"},
	} {
		if code, got := h.do(tc.method, tc.path, map[string]any{}); code != http.StatusNotFound || errorCode(t, got) != "not_found" {
			t.Errorf("%s %s = %d %v, want 404 not_found", tc.method, tc.path, code, got)
		}
	}
}

// A job whose id is a number must win over the job in that row. Registration no longer accepts such an id,
// so the row is given one directly in the store, as an older release could have registered it.
func TestJobCalledLikeANumberWinsOverTheRow(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	h.registerJob() // row 1, job id deploy-backend
	h.src.put(jobsRepo, "j1", "jobs/one.yaml", jobFileWithID(t, "one"))
	second := h.registerJobAt("jobs/one.yaml") // row 2
	if _, err := h.pool.Exec(context.Background(), "UPDATE job_sources SET job_id = '1' WHERE id = $1", int64(second["id"].(float64))); err != nil {
		t.Fatal(err)
	}

	got := h.mustDo("GET", "/api/v1/jobs/1", nil, http.StatusOK)
	if got["job_id"] != "1" {
		t.Errorf("GET /jobs/1 found job %v, want the job called 1 and not row 1", got["job_id"])
	}
	// Row 2 is reachable by number only while no job has the text id "2".
	if got := h.mustDo("GET", "/api/v1/jobs/2", nil, http.StatusOK); got["job_id"] != "1" {
		t.Errorf("GET /jobs/2 found %v, want the job in row 2", got["job_id"])
	}
}

func TestRegisterRefusesAFileWithoutAValidJobId(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	valid := string(fixture(t, "jobs/deploy-backend.yaml"))

	for name, file := range map[string]struct {
		content string // empty: the file does not exist
		want    string // a text the problems must contain
	}{
		"no job line":           {strings.Replace(valid, "job: deploy-backend\n", "", 1), "job"},
		"invalid job id":        {strings.Replace(valid, "job: deploy-backend", "job: Deploy_Backend", 1), "invalid"},
		"job id of digits only": {strings.Replace(valid, "job: deploy-backend", "job: \"7\"", 1), "needs at least one letter"},
		"unparseable YAML":      {"job: [unclosed\n  - : :\n", ""},
		"file does not exist":   {"", "not found"},
	} {
		path := "jobs/" + strings.ReplaceAll(name, " ", "-") + ".yaml"
		if file.content != "" {
			h.src.put(jobsRepo, "j1", path, []byte(file.content))
		}
		code, body := h.do("POST", "/api/v1/jobs", map[string]any{"repo": jobsRepo, "branch": "main", "path": path})
		if code != http.StatusUnprocessableEntity || errorCode(t, body) != "invalid" {
			t.Errorf("%s: register = %d %v, want 422 invalid", name, code, body)
			continue
		}
		problems, _ := body["error"].(map[string]any)["problems"].([]any)
		if len(problems) == 0 {
			t.Errorf("%s: no problems in the answer: %v", name, body)
		} else if text, _ := json.Marshal(problems); !strings.Contains(string(text), file.want) {
			t.Errorf("%s: problems %s do not mention %q", name, text, file.want)
		}
		if n := h.jobSourceCount(); n != 0 {
			t.Fatalf("%s: %d rows stored, want none", name, n)
		}
	}
}

func TestRegisterAcceptsAValidIdWithOtherProblems(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.src.put(jobsRepo, "j1", "jobs/half.yaml", []byte("apiVersion: yumdrake/v1\nkind: Job\njob: half-done\nbogus: true\n"))
	h.src.setHead(jobsRepo, "main", "j1")

	job := h.registerJobAt("jobs/half.yaml")
	if job["problem_count"] == float64(0) || job["problem_count"] == nil {
		t.Errorf("job = %v, want its problems listed", job)
	}
	if job["job_id"] != "half-done" {
		t.Errorf("job_id = %v, want the id the file declares, so the job has an address", job["job_id"])
	}
	h.mustDo("GET", "/api/v1/jobs/half-done", nil, http.StatusOK)
	problems, _ := job["problems"].([]any)
	if len(problems) == 0 {
		t.Errorf("job problems = %v, want some", job["problems"])
	}
	if h.jobSourceCount() != 1 {
		t.Errorf("rows stored = %d, want 1", h.jobSourceCount())
	}
}

func TestRegisterRefusesAJobIdAnotherFileUses(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	h.registerJob()
	h.src.put(jobsRepo, "j1", "jobs/copy.yaml", fixture(t, "jobs/deploy-backend.yaml"))

	code, body := h.do("POST", "/api/v1/jobs", map[string]any{"repo": jobsRepo, "branch": "main", "path": "jobs/copy.yaml"})
	if code != http.StatusConflict || errorCode(t, body) != "conflict" || !strings.Contains(errorMessage(body), "deploy-backend") {
		t.Errorf("duplicate job id = %d %v, want 409 conflict naming the id", code, body)
	}
	if h.jobSourceCount() != 1 {
		t.Errorf("rows stored = %d, want 1", h.jobSourceCount())
	}
}

// A file whose job: line becomes digits only is a problem like any other: the job keeps its last good version.
func TestSyncKeepsTheLastGoodVersionWhenTheJobIdBecomesDigits(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	h.pushJob("j1")
	h.registerJob()

	h.src.put(jobsRepo, "j2", jobPath, jobFileWithID(t, `"7"`))
	h.src.setHead(jobsRepo, "main", "j2")
	got := h.mustDo("POST", "/api/v1/jobs/deploy-backend/sync", nil, http.StatusOK)

	text, _ := json.Marshal(got["problems"])
	if !strings.Contains(string(text), "needs at least one letter") {
		t.Errorf("problems = %s, want the job id problem", text)
	}
	if got["job_id"] != "deploy-backend" || got["runnable"] != true {
		t.Errorf("job_id = %v runnable = %v, want the last good version kept", got["job_id"], got["runnable"])
	}
}
