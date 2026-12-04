//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// addInputsJob stores the job "tuned": the release job plus three inputs, one
// of them required.
func (f *runFixture) addInputsJob() int64 {
	f.t.Helper()
	ctx := context.Background()
	four, no := "4", "false"
	zero, twenty := 0, 20
	job := spec.Job{
		ID: "tuned", Title: "Tuned", Labels: []string{"dev", "prod"},
		Inputs: []spec.Input{
			{Name: "workers", Type: spec.InputInteger, Title: "Number of workers", Default: &four, Min: &zero, Max: &twenty},
			{Name: "clear_cdn", Type: spec.InputBoolean, Title: "Also clear the CDN", Default: &no},
			{Name: "reason", Type: spec.InputText, Title: "Why", Required: true, MaxLength: 50},
		},
		Groups: []spec.Group{{ID: "g", Services: []string{"s1", "s2", "s3", "s4"}}},
		Steps: []spec.Step{
			{Name: "deploy", Use: "ecs-deploy", Group: "g"},
			{Name: "invalidate", Use: "ecs-restart", Group: "g", When: `{input.clear_cdn} == "true"`},
		},
	}
	source, err := store.CreateJobSource(ctx, f.pool, store.JobSource{FolderID: f.folderID, Repo: "acme/jobs", Branch: "main", Path: "tuned.yaml"})
	if err != nil {
		f.t.Fatalf("CreateJobSource: %v", err)
	}
	if err := store.SaveJobGood(ctx, f.pool, source.ID, mustMarshal(f.t, job), "", job.ID, job.Title, "jc1", time.Now()); err != nil {
		f.t.Fatalf("SaveJobGood: %v", err)
	}
	if err := store.SaveJobProblems(ctx, f.pool, source.ID, nil, "jc1", true, time.Now()); err != nil {
		f.t.Fatalf("SaveJobProblems: %v", err)
	}
	return source.ID
}

func withInputsBody(body map[string]any, inputs map[string]any) map[string]any {
	body["inputs"] = inputs
	return body
}

func TestCreateRunTakesTypedInputsAndShowsThem(t *testing.T) {
	f := newRunFixture(t)
	jobID := f.addInputsJob()
	path := fmt.Sprintf("/api/v1/jobs/%d/runs", jobID)

	got := f.mustDo("POST", path, withInputsBody(selectionBody(devEnvironment, false, "s1"),
		map[string]any{"workers": 8, "clear_cdn": true, "reason": "peak"}), http.StatusCreated)
	want := []any{
		map[string]any{"name": "workers", "title": "Number of workers", "type": "integer", "value": "8"},
		map[string]any{"name": "clear_cdn", "title": "Also clear the CDN", "type": "boolean", "value": "true"},
		map[string]any{"name": "reason", "title": "Why", "type": "text", "value": "peak"},
	}
	if !reflect.DeepEqual(got["inputs"], want) {
		t.Errorf("run inputs = %v, want %v", got["inputs"], want)
	}
	// Defaults are filled in and shown.
	again := f.mustDo("POST", path, withInputsBody(selectionBody(devEnvironment, false, "s1"), map[string]any{"reason": "x"}), http.StatusCreated)
	if list, _ := again["inputs"].([]any); len(list) != 3 || list[0].(map[string]any)["value"] != "4" {
		t.Errorf("inputs with defaults = %v", again["inputs"])
	}
	// A run of a job without inputs shows [].
	plain := f.mustDo("POST", fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID), selectionBody(devEnvironment, false, "s1"), http.StatusCreated)
	if list, ok := plain["inputs"].([]any); !ok || len(list) != 0 {
		t.Errorf("inputs of a plain run = %#v, want []", plain["inputs"])
	}
}

// Review focus 3: each way a value can be wrong is refused with a 422 that names the input.
func TestCreateRunRefusesBadInputsNamingEach(t *testing.T) {
	f := newRunFixture(t)
	jobID := f.addInputsJob()
	path := fmt.Sprintf("/api/v1/jobs/%d/runs", jobID)
	cases := []struct {
		name   string
		inputs map[string]any
		want   string
	}{
		{"missing required", map[string]any{}, `input "reason" is required`},
		{"unknown name", map[string]any{"reason": "r", "nope": 1}, `input "nope" is not an input of this job`},
		{"out of range", map[string]any{"reason": "r", "workers": 21}, `input "workers" is 21, must be between 0 and 20`},
		{"wrong type", map[string]any{"reason": "r", "workers": "many"}, `input "workers" must be a whole number`},
		{"a number for a boolean", map[string]any{"reason": "r", "clear_cdn": 1}, `input "clear_cdn" must be true or false`},
		{"a fraction", map[string]any{"reason": "r", "workers": 2.5}, `input "workers" must be a whole number`},
		{"a list", map[string]any{"reason": []string{"a"}}, `input "reason" must be a text, a number or true or false`},
		{"braces", map[string]any{"reason": "{run}"}, `input "reason" must not contain braces`},
		{"too long", map[string]any{"reason": strings.Repeat("x", 51)}, `input "reason" is 51 characters, at most 50 are allowed`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, got := f.post(f.adminToken, path, withInputsBody(selectionBody(devEnvironment, false, "s1"), tc.inputs))
			if code != http.StatusUnprocessableEntity || errorCode(t, got) != "invalid" {
				t.Fatalf("%d %v, want 422 invalid", code, got)
			}
			problems, _ := got["error"].(map[string]any)["problems"].([]any)
			if len(problems) == 0 || !strings.Contains(fmt.Sprint(problems), tc.want) {
				t.Errorf("problems = %v, want one containing %q", problems, tc.want)
			}
		})
	}
	runs, err := store.ListRuns(context.Background(), f.pool, store.RunFilter{})
	if err != nil || len(runs) != 0 {
		t.Fatalf("%d runs (%v) after refusals, want none", len(runs), err)
	}
	// A job without inputs refuses an answer.
	code, got := f.post(f.adminToken, fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID), withInputsBody(selectionBody(devEnvironment, false, "s1"), map[string]any{"x": "1"}))
	if code != http.StatusUnprocessableEntity {
		t.Errorf("an input for a job without inputs = %d %v, want 422", code, got)
	}
}

func TestTheApprovalListShowsTheRunsInputs(t *testing.T) {
	f := newRunFixture(t)
	jobID := f.addInputsJob()
	starter := f.newUser("starter")
	created := f.mustDo("POST", fmt.Sprintf("/api/v1/jobs/%d/runs", jobID), withInputsBody(selectionBody(prodEnvironment, false, "s1"), map[string]any{"reason": "peak", "workers": 12}), http.StatusCreated)
	id := int64(created["id"].(float64))
	f.exec(`UPDATE runs SET state = 'waiting_approval', manifest_id = 'm1', approval_required = true, requested_by = $2 WHERE id = $1`, id, starter.ID)
	now := time.Now()
	if _, err := store.RequestApproval(context.Background(), f.pool, store.Approval{RunID: id, ManifestID: "m1", RequestedBy: starter.ID, RequestedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatalf("RequestApproval: %v", err)
	}
	got := f.mustDo("GET", "/api/v1/approvals", nil, http.StatusOK)
	items, _ := got["approvals"].([]any)
	if len(items) != 1 {
		t.Fatalf("approvals = %v", got)
	}
	inputs, _ := items[0].(map[string]any)["inputs"].([]any)
	if len(inputs) != 3 || inputs[0].(map[string]any)["value"] != "12" || inputs[2].(map[string]any)["value"] != "peak" {
		t.Errorf("approval inputs = %v", inputs)
	}
}

func scheduleWithInputs(inputs map[string]any) map[string]any {
	body := weeklyBody("Tuned nightly")
	body["job"] = "tuned"
	body["inputs"] = inputs
	return body
}

func TestScheduleKeepsAndChecksItsInputs(t *testing.T) {
	f := newRunFixture(t)
	f.addInputsJob()
	token, _ := f.schedulers("noa")

	rec := f.as(token, "POST", "/api/v1/schedules", scheduleWithInputs(map[string]any{"reason": "nightly", "workers": 6}))
	f.expect(rec, http.StatusCreated, "")
	created := decodeObject(t, rec)
	// The final values, as a run keeps them: the defaults are filled in when the schedule is saved.
	if !reflect.DeepEqual(created["inputs"], map[string]any{"reason": "nightly", "workers": "6", "clear_cdn": "false"}) {
		t.Errorf("schedule inputs = %v, want the final values as text", created["inputs"])
	}
	detail := decodeObject(t, f.as(token, "GET", schedulePath(created, ""), nil))
	if !reflect.DeepEqual(detail["inputs"], created["inputs"]) {
		t.Errorf("detail inputs = %v", detail["inputs"])
	}

	bad := f.as(token, "POST", "/api/v1/schedules", scheduleWithInputs(map[string]any{}))
	f.expect(bad, http.StatusUnprocessableEntity, "")
	if msg := messageOf(bad); !strings.Contains(msg, `input "reason" is required`) {
		t.Errorf("message = %q, want the required input named", msg)
	}
	problems, _ := decodeObject(t, bad)["error"].(map[string]any)["problems"].([]any)
	if len(problems) != 1 || !strings.Contains(fmt.Sprint(problems), `input "reason" is required`) {
		t.Errorf("problems = %v, want the named problem as a list", problems)
	}

	// A schedule of a job without inputs has {}.
	plain := f.saved(token, "Plain")
	if !reflect.DeepEqual(plain["inputs"], map[string]any{}) {
		t.Errorf("inputs of a plain schedule = %#v, want {}", plain["inputs"])
	}
}
