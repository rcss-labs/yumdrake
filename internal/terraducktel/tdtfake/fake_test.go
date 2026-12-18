package tdtfake_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/terraducktel"
	"github.com/rcss-labs/yumdrake/internal/terraducktel/tdtfake"
)

const testKey = "tdt_test_key"

func call(t *testing.T, method, target, key, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, b
}

func statusOfRun(t *testing.T, srv *tdtfake.Server, id string) string {
	t.Helper()
	code, b := call(t, http.MethodGet, srv.URL+"/api/v1/runs/"+id, testKey, "")
	if code != http.StatusOK {
		t.Fatalf("GET run %s: HTTP %d: %s", id, code, b)
	}
	var run terraducktel.Run
	if err := json.Unmarshal(b, &run); err != nil {
		t.Fatal(err)
	}
	return run.Status
}

func createRun(t *testing.T, srv *tdtfake.Server, workspaceID, command string) string {
	t.Helper()
	code, b := call(t, http.MethodPost, srv.URL+"/api/v1/workspaces/"+workspaceID+"/runs", testKey,
		`{"command":"`+command+`"}`)
	if code != http.StatusCreated {
		t.Fatalf("POST runs: HTTP %d: %s", code, b)
	}
	var run terraducktel.Run
	if err := json.Unmarshal(b, &run); err != nil {
		t.Fatal(err)
	}
	return run.ID
}

func TestAnApplyRunWaitsForApprovalThenApplies(t *testing.T) {
	srv := tdtfake.New(t, testKey)
	srv.AddWorkspace(terraducktel.Workspace{ID: "ws-1", Name: "prod-net"})
	srv.NextRun(tdtfake.Script{PlanPolls: 1, ApplyPolls: 1})

	id := createRun(t, srv, "ws-1", terraducktel.CommandApply)
	if id != "run-1" {
		t.Fatalf("first run id = %q, want run-1", id)
	}

	var seen []string
	for i := 0; i < 3; i++ {
		seen = append(seen, statusOfRun(t, srv, id))
	}
	if got := strings.Join(seen, ","); got != "planning,planning,awaiting_approval" {
		t.Fatalf("plan statuses = %s", got)
	}

	// Waiting for approval does not move the run on by itself.
	if got := statusOfRun(t, srv, id); got != terraducktel.StatusAwaitingApproval {
		t.Fatalf("status while unapproved = %q, want awaiting_approval", got)
	}

	code, b := call(t, http.MethodPost, srv.URL+"/api/v1/runs/"+id+"/approve", testKey, `{"comment":"looks fine"}`)
	if code != http.StatusOK {
		t.Fatalf("approve: HTTP %d: %s", code, b)
	}
	if got := statusOfRun(t, srv, id); got != terraducktel.StatusApplying {
		t.Fatalf("status after approve = %q, want applying", got)
	}

	seen = seen[:0]
	for i := 0; i < 3; i++ {
		seen = append(seen, statusOfRun(t, srv, id))
	}
	if last := seen[len(seen)-1]; last != terraducktel.StatusApplied {
		t.Fatalf("apply statuses = %s, want the run to end applied", strings.Join(seen, ","))
	}
	if run := srv.Run(id); run.CompletedAt == nil {
		t.Fatal("applied run has no completed_at")
	}

	var approveCall *tdtfake.Call
	for _, c := range srv.Calls() {
		if strings.HasSuffix(c.Path, "/approve") {
			c := c
			approveCall = &c
		}
	}
	if approveCall == nil {
		t.Fatal("approve call was not recorded")
	}
	if approveCall.Body != `{"comment":"looks fine"}` {
		t.Fatalf("approve body = %q", approveCall.Body)
	}
	if approveCall.Authorization != "Bearer "+testKey {
		t.Fatalf("approve authorization = %q", approveCall.Authorization)
	}
}

func TestCancelIsRefusedWhileApplying(t *testing.T) {
	srv := tdtfake.New(t, testKey)
	srv.AddWorkspace(terraducktel.Workspace{ID: "ws-1"})
	srv.NextRun(tdtfake.Script{ApplyPolls: 5})

	id := createRun(t, srv, "ws-1", terraducktel.CommandApply)
	for statusOfRun(t, srv, id) != terraducktel.StatusAwaitingApproval {
		// Reads advance the run until it waits for approval.
	}
	if code, b := call(t, http.MethodPost, srv.URL+"/api/v1/runs/"+id+"/approve", testKey, ""); code != http.StatusOK {
		t.Fatalf("approve: HTTP %d: %s", code, b)
	}

	code, b := call(t, http.MethodPost, srv.URL+"/api/v1/runs/"+id+"/cancel", testKey, "")
	if code != http.StatusConflict {
		t.Fatalf("cancel while applying: HTTP %d, want 409", code)
	}
	if !strings.Contains(string(b), "run cannot be cancelled") {
		t.Fatalf("cancel refusal body = %s", b)
	}
	if got := srv.Run(id).Status; got != terraducktel.StatusApplying {
		t.Fatalf("status after refused cancel = %q, want applying", got)
	}
}

func TestARunMovesToApplyingWhenApprovedOutside(t *testing.T) {
	srv := tdtfake.New(t, testKey)
	srv.AddWorkspace(terraducktel.Workspace{ID: "ws-1"})
	srv.NextRun(tdtfake.Script{ApproveOutsideAfter: 2, OutsideReviewer: "reviewer-7", ApplyPolls: 1})

	id := createRun(t, srv, "ws-1", terraducktel.CommandApply)
	for i := 0; i < 20; i++ {
		if statusOfRun(t, srv, id) == terraducktel.StatusApplying {
			break
		}
	}
	run := srv.Run(id)
	if run.Status != terraducktel.StatusApplying && run.Status != terraducktel.StatusApplied {
		t.Fatalf("status = %q, want the run to move on after an outside approval", run.Status)
	}
	if run.ReviewerID != "reviewer-7" {
		t.Fatalf("reviewer_id = %q, want reviewer-7", run.ReviewerID)
	}
}

func TestWorkspacesFilterByTagsAndVisibility(t *testing.T) {
	srv := tdtfake.New(t, testKey)
	srv.AddWorkspace(terraducktel.Workspace{ID: "ws-a", Tags: map[string]string{"env": "prod", "team": "net"}})
	srv.AddWorkspace(terraducktel.Workspace{ID: "ws-b", Tags: map[string]string{"env": "prod"}})
	srv.AddWorkspace(terraducktel.Workspace{ID: "ws-c", Tags: map[string]string{"env": "dev", "team": "net"}})

	ids := func(target string) string {
		t.Helper()
		code, b := call(t, http.MethodGet, srv.URL+"/api/v1/workspaces"+target, testKey, "")
		if code != http.StatusOK {
			t.Fatalf("GET %s: HTTP %d: %s", target, code, b)
		}
		var list []terraducktel.Workspace
		if err := json.Unmarshal(b, &list); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, ws := range list {
			out = append(out, ws.ID)
		}
		return strings.Join(out, ",")
	}

	if got := ids("?tag=" + url.QueryEscape("env=prod") + "&tag=" + url.QueryEscape("team=net")); got != "ws-a" {
		t.Fatalf("env=prod AND team=net matched %q, want ws-a", got)
	}
	if got := ids("?tag=" + url.QueryEscape("team")); got != "ws-a,ws-c" {
		t.Fatalf("bare tag key matched %q, want ws-a,ws-c", got)
	}

	srv.SetVisible("ws-b")
	if got := ids("?tag=" + url.QueryEscape("env=prod")); got != "ws-b" {
		t.Fatalf("visible prod workspaces = %q, want ws-b", got)
	}
	if code, _ := call(t, http.MethodGet, srv.URL+"/api/v1/workspaces/ws-a", testKey, ""); code != http.StatusForbidden {
		t.Fatalf("hidden workspace detail: HTTP %d, want 403", code)
	}
}

func TestRequestsWithoutTheKeyAreRefused(t *testing.T) {
	srv := tdtfake.New(t, testKey)
	srv.AddWorkspace(terraducktel.Workspace{ID: "ws-1"})

	for _, key := range []string{"", "tdt_wrong"} {
		code, b := call(t, http.MethodGet, srv.URL+"/api/v1/workspaces/ws-1", key, "")
		if code != http.StatusUnauthorized {
			t.Fatalf("key %q: HTTP %d, want 401", key, code)
		}
		if strings.TrimSpace(string(b)) != `{"detail":"invalid api key"}` {
			t.Fatalf("401 body = %s", b)
		}
	}

	code, b := call(t, http.MethodGet, srv.URL+"/api/v1/server-info", "", "")
	if code != http.StatusOK {
		t.Fatalf("server-info without key: HTTP %d: %s", code, b)
	}
}
