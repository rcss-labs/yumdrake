//go:build integration

package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func withConfigBranch(body map[string]any, branch string) map[string]any {
	group := body["selection"].(map[string]any)["g"].(map[string]any)
	group["config_branch"] = branch
	return body
}

func TestRunKeepsTheConfigBranchOfItsSelection(t *testing.T) {
	f := newRunFixture(t)
	body := withConfigBranch(selectionBody(devEnvironment, false, "s1"), "hotfix/env")
	created := f.mustDo("POST", fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID), body, http.StatusCreated)

	detail := f.mustDo("GET", fmt.Sprintf("/api/v1/runs/%d", int64(created["id"].(float64))), nil, http.StatusOK)
	selection, _ := detail["selection"].(map[string]any)
	group, _ := selection["g"].(map[string]any)
	if group["config_branch"] != "hotfix/env" || group["version"] != "1.0" {
		t.Errorf("run selection = %v, want version 1.0 and config_branch hotfix/env", detail["selection"])
	}

	// Without a choice the field is left out.
	plain := f.newRun(f.jobID, devEnvironment, "s1")
	detail = f.mustDo("GET", fmt.Sprintf("/api/v1/runs/%d", plain), nil, http.StatusOK)
	group, _ = detail["selection"].(map[string]any)["g"].(map[string]any)
	if _, present := group["config_branch"]; present {
		t.Errorf("run selection = %v, want no config_branch when none was chosen", detail["selection"])
	}
}

func TestRunRefusesAnInvalidConfigBranch(t *testing.T) {
	f := newRunFixture(t)
	body := withConfigBranch(selectionBody(devEnvironment, false, "s1"), "bad branch")
	rec := f.send(sent{method: "POST", path: fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID), bearer: f.adminToken, body: body})
	f.expect(rec, http.StatusUnprocessableEntity, "")
	// The body says what is wrong in the problems; the message is the same for any selection.
	want := `group \"g\": config branch \"bad branch\" is not a valid branch name`
	if body := rec.Body.String(); !strings.Contains(body, want) {
		t.Errorf("body = %s, want it to contain %s", body, want)
	}
}

func TestScheduleKeepsTheConfigBranchOfItsSelection(t *testing.T) {
	f := newRunFixture(t)
	token, _ := f.schedulers("noa")
	body := weeklyBody("With a branch")
	withConfigBranch(body, "release/2.1")
	rec := f.as(token, "POST", "/api/v1/schedules", body)
	f.expect(rec, http.StatusCreated, "")
	created := decodeObject(t, rec)
	group, _ := created["selection"].(map[string]any)["g"].(map[string]any)
	if group["config_branch"] != "release/2.1" {
		t.Errorf("selection = %v, want config_branch release/2.1", created["selection"])
	}

	// A schedule saved without one keeps its stored shape.
	plain := f.saved(token, "Plain")
	group, _ = plain["selection"].(map[string]any)["g"].(map[string]any)
	if _, present := group["config_branch"]; present {
		t.Errorf("selection = %v, want no config_branch", plain["selection"])
	}
}

func TestRestoreRunDetailHasNoSelection(t *testing.T) {
	f := newRunFixture(t)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	// A restore stores its own bookkeeping under the group "restore"; that is not a selection of the POST shape.
	f.exec(`UPDATE runs SET kind = 'restore', selection = '{"restore":{"services":{"s1":"1.0"}}}' WHERE id = $1`, id)
	detail := f.mustDo("GET", fmt.Sprintf("/api/v1/runs/%d", id), nil, http.StatusOK)
	selection, ok := detail["selection"].(map[string]any)
	if !ok || len(selection) != 0 {
		t.Errorf("restore selection = %v, want an empty object", detail["selection"])
	}
}
