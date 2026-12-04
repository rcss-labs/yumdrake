//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// A person who may see the parent but may not look into the job it started
// learns that a run was started by the step, and nothing else: no number, job,
// state or plan. A person who may look into it sees all of those.
func TestStartedRunIsOnlyAnnouncedToSomeoneWhoMayNotLookIntoItsJob(t *testing.T) {
	f := newRunFixture(t)
	parent := f.newRun(f.jobID, devEnvironment, "s1")
	child := f.newRun(f.otherJobID, devEnvironment, "s2")
	legs := f.legIDs(parent)
	var legID int64
	for key, id := range legs {
		if key != "resolve" && legID == 0 {
			legID = id
		}
	}
	f.exec(`UPDATE legs SET step_id = (SELECT id FROM run_steps WHERE run_id = $1 AND name = 'deploy') WHERE id = $2`, parent, legID)
	f.exec(`UPDATE run_steps SET use = 'run-job', name = 'deploy' WHERE run_id = $1 AND name = 'deploy'`, parent)
	f.exec(`UPDATE runs SET started_by_run_id = $1, started_by_leg_id = $2, via = 'run-job' WHERE id = $3`, parent, legID, child)
	otherFolder := f.createFolder("child-folder")
	tree := []map[string]any{{"step": "deploy", "job": "child", "folder_id": otherFolder, "job_snapshot": nil, "selection": map[string]any{}}}
	f.exec(`UPDATE runs SET tree = $2 WHERE id = $1`, parent, mustMarshal(t, tree))
	f.storePlan(parent, manifest.Manifest{RunID: parent, Environment: devEnvironment, Label: "dev", AWSAccount: "111122223333",
		Children: []manifest.ChildPlan{{Step: "deploy", Job: "child", Manifest: manifest.Manifest{
			Environment: devEnvironment, Label: "dev", Services: []manifest.Service{{Name: "s2", Version: "9.9"}}}}}})

	f.exec(`UPDATE legs SET state = 'failed', failure_short = 'job child failed', failure_detail = 'run #4242 of job child failed', outputs = '{"run":"4242","result":"failed"}' WHERE id = $1`, legID)
	outsider := f.userWith("outsider", store.Grant{Action: "view_logs", Label: "dev", FolderID: f.folderID})
	insider := f.userWith("insider", store.Grant{Action: "view_logs", Label: "dev", FolderID: otherFolder})

	type started struct {
		Step    string `json:"step"`
		Visible bool   `json:"visible"`
		Run     int64  `json:"run"`
		JobID   string `json:"job_id"`
		State   string `json:"state"`
	}
	read := func(token string) []started {
		code, raw := f.doRaw("GET", runPath(parent, ""), token, nil)
		if code != http.StatusOK {
			t.Fatalf("GET run = %d %s", code, raw)
		}
		var body struct {
			StartedRuns []started `json:"started_runs"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		return body.StartedRuns
	}
	if got := read(outsider); len(got) != 1 || got[0].Step != "deploy" || got[0].Visible || got[0].Run != 0 || got[0].JobID != "" || got[0].State != "" {
		t.Errorf("the outsider sees only that a run was started: %+v", got)
	}
	if got := read(insider); len(got) != 1 || !got[0].Visible || got[0].Run != child || got[0].JobID == "" {
		t.Errorf("the insider sees the run: %+v", got)
	}

	legOf := func(token string) (detail string, outputs map[string]string) {
		code, raw := f.doRaw("GET", runPath(parent, ""), token, nil)
		if code != http.StatusOK {
			t.Fatalf("GET run = %d %s", code, raw)
		}
		var body struct {
			Legs []struct {
				ID            int64             `json:"id"`
				FailureShort  string            `json:"failure_short"`
				FailureDetail string            `json:"failure_detail"`
				Outputs       map[string]string `json:"outputs"`
			} `json:"legs"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		for _, l := range body.Legs {
			if l.ID == legID {
				if l.FailureShort != "job child failed" {
					t.Errorf("the short reason is not about the number: %q", l.FailureShort)
				}
				return l.FailureDetail, l.Outputs
			}
		}
		t.Fatalf("leg %d not in %s", legID, raw)
		return "", nil
	}
	if detail, outputs := legOf(outsider); detail != "" || len(outputs) != 0 {
		t.Errorf("the outsider does not see the number of the run: %q %v", detail, outputs)
	}
	if detail, outputs := legOf(insider); detail == "" || outputs["run"] != "4242" {
		t.Errorf("the insider sees the detail and the number: %q %v", detail, outputs)
	}

	plan := func(token string) []planChildView {
		code, raw := f.doRaw("GET", runPath(parent, "/plan"), token, nil)
		if code != http.StatusOK {
			t.Fatalf("GET plan = %d %s", code, raw)
		}
		var view planView
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatal(err)
		}
		if body := string(raw); len(view.Children) > 0 && !view.Children[0].Visible && containsAny(body, "9.9", "\"s2\"") {
			t.Errorf("the hidden child's plan leaked: %s", body)
		}
		return view.Children
	}
	if got := plan(outsider); len(got) != 1 || got[0].Visible || got[0].Plan != nil || got[0].Job != "" {
		t.Errorf("the outsider's plan shows the child without content: %+v", got)
	}
	if got := plan(insider); len(got) != 1 || !got[0].Visible || got[0].Plan == nil || len(got[0].Plan.Services) != 1 {
		t.Errorf("the insider's plan shows the child's plan: %+v", got)
	}
}

func containsAny(s string, parts ...string) bool {
	for _, p := range parts {
		for i := 0; i+len(p) <= len(s); i++ {
			if s[i:i+len(p)] == p {
				return true
			}
		}
	}
	return false
}
