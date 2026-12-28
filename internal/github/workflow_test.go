package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStartWorkflowSendsOneRequestAndReturnsTheRunGitHubNames(t *testing.T) {
	var requests atomic.Int32
	var gotBody map[string]any
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodPost || r.URL.EscapedPath() != "/repos/o/r/actions/workflows/smoke.yml/dispatches" {
			t.Errorf("request = %s %s", r.Method, r.URL.EscapedPath())
		}
		if r.Header.Get("Authorization") != "Bearer "+testToken || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("headers = %v", r.Header)
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &gotBody); err != nil {
			t.Errorf("body %q: %v", body, err)
		}
		_, _ = fmt.Fprint(w, `{"workflow_run_id":4242,"run_url":"https://api.example/runs/4242","html_url":"https://example/o/r/actions/runs/4242"}`)
	}))
	run, err := c.StartWorkflow(context.Background(), "o/r", "smoke.yml", "release/1", map[string]string{"env": "dev-1", "note": `a "quoted" {value}`})
	if err != nil {
		t.Fatal(err)
	}
	if run.RunID != 4242 || run.HTMLURL != "https://example/o/r/actions/runs/4242" {
		t.Errorf("run = %+v", run)
	}
	if requests.Load() != 1 {
		t.Errorf("requests = %d, want 1", requests.Load())
	}
	inputs, _ := gotBody["inputs"].(map[string]any)
	if gotBody["ref"] != "release/1" || inputs["env"] != "dev-1" || inputs["note"] != `a "quoted" {value}` || len(gotBody) != 2 {
		t.Errorf("body = %v", gotBody)
	}
}

// GitHub names the run only to a request for an API version that does so; every other request gets 204 and no body.
func TestStartWorkflowAsksForTheAPIVersionThatNamesTheRun(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-GitHub-Api-Version") != "2026-03-10" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_, _ = fmt.Fprint(w, `{"workflow_run_id":4242,"html_url":"https://example/o/r/actions/runs/4242"}`)
	}))
	run, err := c.StartWorkflow(context.Background(), "o/r", "smoke.yml", "main", nil)
	if err != nil || run.RunID != 4242 {
		t.Fatalf("run = %+v, err = %v, want the run GitHub named", run, err)
	}
}

func TestStartWorkflowWithoutARunIdAnswersZero(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter){
		"204":           func(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) },
		"200 empty":     func(w http.ResponseWriter) { w.WriteHeader(http.StatusOK) },
		"200 no id":     func(w http.ResponseWriter) { _, _ = fmt.Fprint(w, `{"ok":true}`) },
		"200 not json":  func(w http.ResponseWriter) { _, _ = fmt.Fprint(w, `<html>`) },
		"200 zero id":   func(w http.ResponseWriter) { _, _ = fmt.Fprint(w, `{"workflow_run_id":0}`) },
		"200 negative":  func(w http.ResponseWriter) { _, _ = fmt.Fprint(w, `{"workflow_run_id":-5}`) },
		"200 as string": func(w http.ResponseWriter) { _, _ = fmt.Fprint(w, `{"workflow_run_id":"7"}`) },
	} {
		t.Run(name, func(t *testing.T) {
			c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { answer(w) }))
			run, err := c.StartWorkflow(context.Background(), "o/r", "smoke.yml", "main", nil)
			if err != nil || run.RunID != 0 {
				t.Fatalf("run = %+v, err = %v", run, err)
			}
		})
	}
}

func TestStartWorkflowRefusedByGitHubIsDefiniteAndSaysWhy(t *testing.T) {
	for _, status := range []int{http.StatusUnprocessableEntity, http.StatusForbidden, http.StatusNotFound, http.StatusBadRequest} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var requests atomic.Int32
			c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, `{"message":"Workflow does not have 'workflow_dispatch' trigger."}`)
			}))
			_, err := c.StartWorkflow(context.Background(), "o/r", "smoke.yml", "main", nil)
			var rejected *DispatchRejectedError
			if !errors.As(err, &rejected) || rejected.Status != status {
				t.Fatalf("err = %v", err)
			}
			if IsDispatchUnanswered(err) {
				t.Error("a refusal is an answer: nothing was started")
			}
			if status == http.StatusNotFound && !errors.Is(err, ErrNotFound) {
				t.Errorf("a 404 should be ErrNotFound: %v", err)
			}
			if strings.Contains(err.Error(), testToken) || !strings.Contains(rejected.Message, "workflow_dispatch") {
				t.Errorf("message = %q, error = %q", rejected.Message, err)
			}
			if requests.Load() != 1 {
				t.Errorf("requests = %d", requests.Load())
			}
		})
	}
}

func TestStartWorkflowTurnedAwayByTheRateLimitIsDefiniteAndNotRepeated(t *testing.T) {
	var requests atomic.Int32
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	_, err := c.StartWorkflow(context.Background(), "o/r", "smoke.yml", "main", nil)
	var limited *RateLimitError
	if !errors.As(err, &limited) || IsDispatchUnanswered(err) || requests.Load() != 1 {
		t.Fatalf("err = %v, requests = %d", err, requests.Load())
	}
}

// A request that got no answer may have started the workflow. It is reported
// as unanswered and never sent a second time by the client itself.
func TestStartWorkflowWithoutAnAnswerIsUnansweredAndSentOnce(t *testing.T) {
	cases := map[string]func(w http.ResponseWriter, r *http.Request){
		"server error":    func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"bad gateway":     func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) },
		"request timeout": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusRequestTimeout) },
		"dropped connection": func(w http.ResponseWriter, r *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		},
	}
	for name, handler := range cases {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				handler(w, r)
			}))
			_, err := c.StartWorkflow(context.Background(), "o/r", "smoke.yml", "main", nil)
			if !IsDispatchUnanswered(err) {
				t.Fatalf("err = %v", err)
			}
			if strings.Contains(err.Error(), testToken) {
				t.Errorf("error leaks the token: %v", err)
			}
			time.Sleep(50 * time.Millisecond)
			if requests.Load() != 1 {
				t.Errorf("requests = %d, want 1: an unanswered start is never repeated", requests.Load())
			}
		})
	}
}

func TestStartWorkflowThatTimesOutIsUnanswered(t *testing.T) {
	release := make(chan struct{})
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	c, err := New(srv.URL, srv.Client(), Credentials{Method: "token", Token: testToken})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = c.StartWorkflow(ctx, "o/r", "smoke.yml", "main", nil)
	if !IsDispatchUnanswered(err) {
		t.Fatalf("err = %v", err)
	}
	if requests.Load() != 1 {
		t.Errorf("requests = %d", requests.Load())
	}
}

func TestStartWorkflowRefusesWhatCouldReachAnotherUrlWithoutARequest(t *testing.T) {
	var requests atomic.Int32
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }))
	for _, file := range []string{"", "a/b.yml", "../x.yml", "x.yml?y=1", "x.yml#z", "a b.yml", "x%2f.yml", "smoke", "a.yml\n"} {
		if _, err := c.StartWorkflow(context.Background(), "o/r", file, "main", nil); err == nil || IsDispatchUnanswered(err) {
			t.Errorf("workflow %q: err = %v", file, err)
		}
	}
	if _, err := c.StartWorkflow(context.Background(), "o/r", "smoke.yml", "", nil); err == nil {
		t.Error("an empty ref was accepted")
	}
	if _, err := c.StartWorkflow(context.Background(), "o", "smoke.yml", "main", nil); err == nil {
		t.Error("a repo without a name was accepted")
	}
	if requests.Load() != 0 {
		t.Errorf("requests = %d, want 0", requests.Load())
	}
}

func TestFindWorkflowRunsAsksForTheRightRunsAndFiltersWhatItGets(t *testing.T) {
	since := time.Date(2026, 12, 4, 10, 0, 5, 0, time.UTC)
	var query map[string][]string
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/repos/o/r/actions/workflows/smoke.yml/runs" {
			t.Errorf("path = %s", r.URL.EscapedPath())
		}
		query = r.URL.Query()
		_, _ = fmt.Fprint(w, `{"workflow_runs":[
			{"id":1,"event":"workflow_dispatch","head_branch":"main","created_at":"2026-12-04T10:00:06Z","actor":{"login":"yumdrake-bot"},"html_url":"u1","status":"queued"},
			{"id":2,"event":"push","head_branch":"main","created_at":"2026-12-04T10:00:06Z","actor":{"login":"yumdrake-bot"}},
			{"id":3,"event":"workflow_dispatch","head_branch":"other","created_at":"2026-12-04T10:00:06Z","actor":{"login":"yumdrake-bot"}},
			{"id":4,"event":"workflow_dispatch","head_branch":"main","created_at":"2026-12-04T10:00:04Z","actor":{"login":"yumdrake-bot"}},
			{"id":5,"event":"workflow_dispatch","head_branch":"main","created_at":"2026-12-04T10:00:07Z","actor":{"login":"someone-else"}},
			{"id":6,"event":"workflow_dispatch","head_branch":"main","created_at":"2026-12-04T10:00:05Z","actor":{"login":"Yumdrake-Bot"}},
			{"id":7,"event":"workflow_dispatch","head_branch":"main","created_at":"2026-12-04T10:00:09Z","actor":{"login":"yumdrake-bot"}}
		]}`)
	}))
	runs, err := c.FindWorkflowRuns(context.Background(), "o/r", "smoke.yml", "refs/heads/main", "yumdrake-bot", since)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, run := range runs {
		ids = append(ids, run.ID)
	}
	if fmt.Sprint(ids) != "[1 6 7]" {
		t.Errorf("ids = %v: only dispatches of the ref, by the actor, created at or after the request count", ids)
	}
	if runs[0].HTMLURL != "u1" || runs[0].Status != "queued" {
		t.Errorf("run = %+v", runs[0])
	}
	if query["event"][0] != "workflow_dispatch" || query["branch"][0] != "main" || query["actor"][0] != "yumdrake-bot" || query["per_page"][0] != "100" {
		t.Errorf("query = %v", query)
	}
}

func TestGetWorkflowRunReadsStatusConclusionAndLink(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/actions/runs/99" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = fmt.Fprint(w, `{"id":99,"status":"completed","conclusion":"failure","html_url":"https://example/runs/99","event":"workflow_dispatch","head_branch":"main","created_at":"2026-12-04T10:00:06Z","actor":{"login":"bot"}}`)
	}))
	run, err := c.GetWorkflowRun(context.Background(), "o/r", 99)
	if err != nil || run.ID != 99 || run.Status != "completed" || run.Conclusion != "failure" || run.HTMLURL != "https://example/runs/99" {
		t.Fatalf("run = %+v, err = %v", run, err)
	}
	notFound := newTokenClient(t, http.NotFoundHandler())
	if _, err := notFound.GetWorkflowRun(context.Background(), "o/r", 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestWorkflowRunJobsListsEveryPage(t *testing.T) {
	var pages atomic.Int32
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages.Add(1)
		if r.URL.Path != "/repos/o/r/actions/runs/99/jobs" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if r.URL.Query().Get("page") == "2" {
			_, _ = fmt.Fprint(w, `{"total_count":101,"jobs":[{"name":"last","status":"completed","conclusion":"failure"}]}`)
			return
		}
		var jobs []string
		for i := 0; i < 100; i++ {
			jobs = append(jobs, fmt.Sprintf(`{"name":"job-%d","status":"completed","conclusion":"success"}`, i))
		}
		_, _ = fmt.Fprintf(w, `{"total_count":101,"jobs":[%s]}`, strings.Join(jobs, ","))
	}))
	jobs, err := c.WorkflowRunJobs(context.Background(), "o/r", 99)
	if err != nil || len(jobs) != 101 || jobs[100].Name != "last" || jobs[100].Conclusion != "failure" || pages.Load() != 2 {
		t.Fatalf("jobs = %d, pages = %d, err = %v", len(jobs), pages.Load(), err)
	}
}

func TestCancelWorkflowRun(t *testing.T) {
	var got string
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.Path
		w.WriteHeader(http.StatusAccepted)
	}))
	if err := c.CancelWorkflowRun(context.Background(), "o/r", 99); err != nil {
		t.Fatal(err)
	}
	if got != "POST /repos/o/r/actions/runs/99/cancel" {
		t.Errorf("request = %s", got)
	}
	conflict := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusConflict) }))
	if err := conflict.CancelWorkflowRun(context.Background(), "o/r", 99); !errors.Is(err, ErrRunNotCancellable) {
		t.Errorf("a finished run answers 409: err = %v", err)
	}
}

func TestActorLoginOfAToken(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/user" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = fmt.Fprint(w, `{"login":"ci-user"}`)
	}))
	login, err := c.ActorLogin(context.Background())
	if err != nil || login != "ci-user" {
		t.Fatalf("login = %q, err = %v", login, err)
	}
}

func TestActorLoginOfAnApp(t *testing.T) {
	key := newTestKey(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			verifyJWT(t, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), &key.PublicKey)
			_, _ = fmt.Fprint(w, `{"slug":"yumdrake-ci"}`)
			return
		}
		t.Errorf("unexpected request %s", r.URL.Path)
	}))
	defer srv.Close()
	c, err := New(srv.URL, srv.Client(), Credentials{Method: "app", AppID: 42, InstallationID: 77, PrivateKeyPEM: keyPEM(key)})
	if err != nil {
		t.Fatal(err)
	}
	login, err := c.ActorLogin(context.Background())
	if err != nil || login != "yumdrake-ci[bot]" {
		t.Fatalf("login = %q, err = %v", login, err)
	}
}

func TestDefaultBranch(t *testing.T) {
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = fmt.Fprint(w, `{"default_branch":"trunk"}`)
	}))
	branch, err := c.DefaultBranch(context.Background(), "o/r")
	if err != nil || branch != "trunk" {
		t.Fatalf("branch = %q, err = %v", branch, err)
	}
}

func TestWorkflowFilePathAndDispatchTrigger(t *testing.T) {
	var path, ref string
	c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, ref = r.URL.Path, r.URL.Query().Get("ref")
		_, _ = fmt.Fprint(w, `{"type":"file","encoding":"base64","content":"b246CiAgd29ya2Zsb3dfZGlzcGF0Y2g6Cg=="}`)
	}))
	content, err := c.ReadWorkflowFile(context.Background(), "o/r", "release/1", "smoke.yml")
	if err != nil || path != "/repos/o/r/contents/.github/workflows/smoke.yml" || ref != "release/1" {
		t.Fatalf("path = %s ref = %s err = %v", path, ref, err)
	}
	if ok, err := WorkflowCanBeStartedByHand(content); err != nil || !ok {
		t.Errorf("ok = %v, err = %v, content %q", ok, err, content)
	}
	if _, err := c.ReadWorkflowFile(context.Background(), "o/r", "main", "../x.yml"); err == nil {
		t.Error("a path in the workflow name was accepted")
	}
}

func TestWorkflowCanBeStartedByHand(t *testing.T) {
	cases := []struct {
		name, yaml string
		want       bool
	}{
		{"mapping", "on:\n  workflow_dispatch:\n  push:\n", true},
		{"mapping with inputs", "on:\n  workflow_dispatch:\n    inputs:\n      env:\n        required: true\n", true},
		{"scalar", "on: workflow_dispatch\n", true},
		{"list", "on: [push, workflow_dispatch]\n", true},
		{"quoted key", "'on':\n  workflow_dispatch: {}\n", true},
		{"true key as yaml 1.1 reads it", "true:\n  workflow_dispatch:\n", true},
		{"push only", "on:\n  push:\n", false},
		{"push scalar", "on: push\n", false},
		{"list without it", "on: [push, pull_request]\n", false},
		{"only a comment mentions it", "# workflow_dispatch\non:\n  push:\n", false},
		{"a job named like it", "on:\n  push:\njobs:\n  workflow_dispatch:\n    runs-on: x\n", false},
		{"no on", "name: x\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := WorkflowCanBeStartedByHand([]byte(tc.yaml))
			if err != nil || got != tc.want {
				t.Errorf("got %v, err %v; want %v", got, err, tc.want)
			}
		})
	}
	if _, err := WorkflowCanBeStartedByHand([]byte("on: [unclosed")); err == nil {
		t.Error("broken YAML was accepted")
	}
}

func TestCanStartWorkflowsProbesWithoutStartingAnything(t *testing.T) {
	cases := []struct {
		status  int
		want    bool
		wantErr bool
	}{
		{http.StatusUnprocessableEntity, true, false}, // allowed; the made-up ref was refused
		{http.StatusForbidden, false, false},          // "Resource not accessible by integration"
		{http.StatusNotFound, false, false},
		{http.StatusInternalServerError, false, true},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			var requests atomic.Int32
			var body map[string]any
			c := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				raw, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(raw, &body)
				if r.Method != http.MethodPost || r.URL.Path != "/repos/o/r/actions/workflows/smoke.yml/dispatches" {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
			}))
			got, err := c.CanStartWorkflows(context.Background(), "o/r", "smoke.yml")
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Errorf("got %v, err %v", got, err)
			}
			ref, _ := body["ref"].(string)
			if !strings.HasPrefix(ref, "yumdrake-permission-check-") || requests.Load() != 1 {
				t.Errorf("ref = %q, requests = %d: the probe must name a branch that cannot exist", ref, requests.Load())
			}
		})
	}
	// GitHub accepting the probe means a run was started: that is an error, not a yes.
	accepting := newTokenClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	got, err := accepting.CanStartWorkflows(context.Background(), "o/r", "smoke.yml")
	if got || !errors.Is(err, ErrProbeStartedRun) {
		t.Errorf("got %v, err %v", got, err)
	}
}

func TestCanStartWorkflowsOfAnAppReadsThePermissionAndSendsNoProbe(t *testing.T) {
	for _, tc := range []struct {
		actions string
		want    bool
	}{{"write", true}, {"read", false}, {"", false}} {
		t.Run("actions "+tc.actions, func(t *testing.T) {
			key := newTestKey(t)
			var dispatches atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/dispatches"):
					dispatches.Add(1)
					w.WriteHeader(http.StatusNoContent)
				case r.URL.Path == "/app/installations/77/access_tokens":
					perms := `{}`
					if tc.actions != "" {
						perms = `{"actions":"` + tc.actions + `","contents":"read"}`
					}
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprintf(w, `{"token":"inst","expires_at":%q,"permissions":%s}`, time.Now().Add(10*time.Minute).UTC().Format(time.RFC3339), perms)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			c, err := New(srv.URL, srv.Client(), Credentials{Method: "app", AppID: 42, InstallationID: 77, PrivateKeyPEM: keyPEM(key)})
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.CanStartWorkflows(context.Background(), "o/r", "smoke.yml")
			if err != nil || got != tc.want || dispatches.Load() != 0 {
				t.Errorf("got %v, err %v, dispatches %d", got, err, dispatches.Load())
			}
		})
	}
}
