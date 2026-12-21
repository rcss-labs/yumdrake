//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// failedHandoffRun makes a failed run whose s1 deploy leg has a failure and a log.
func (f *runFixture) failedHandoffRun() int64 {
	f.t.Helper()
	id := f.newRun(f.jobID, devEnvironment, "s1", "s2")
	f.exec(`UPDATE legs SET state = 'succeeded' WHERE run_id = $1 AND state <> 'succeeded'`, id)
	f.exec(`UPDATE legs SET state = 'failed', failure_short = 'task failed', failure_detail = 'CannotPullContainerError for 10.1.2.3'
	        WHERE run_id = $1 AND service = 's1' AND step_id = (SELECT id FROM run_steps WHERE run_id = $1 AND name = 'deploy')`, id)
	f.exec(`UPDATE runs SET state = 'failed', end_reason = 'deploy failed for s1' WHERE id = $1`, id)
	var leg int64
	for key, legID := range f.legIDs(id) {
		if strings.HasPrefix(key, "s1/") {
			var step string
			if err := f.pool.QueryRow(context.Background(), `SELECT rs.name FROM legs l JOIN run_steps rs ON rs.id = l.step_id WHERE l.id = $1`, legID).Scan(&step); err == nil && step == "deploy" {
				leg = legID
			}
		}
	}
	if leg == 0 {
		f.t.Fatal("no deploy leg of s1")
	}
	var lines []store.LogLine
	for i := 1; i <= 300; i++ {
		lines = append(lines, store.LogLine{LegID: leg, Seq: int64(i), Text: fmt.Sprintf("deploy line %d", i)})
	}
	f.addLines(id, lines...)
	return id
}

func (f *runFixture) allowPolicy(send string, redact bool) {
	f.t.Helper()
	s := store.DefaultAssistantSettings()
	s.Policy.Default = store.LabelPolicy{Send: send, Redact: redact}
	if err := store.SaveAssistantSettings(context.Background(), f.pool, s); err != nil {
		f.t.Fatal(err)
	}
}

func handoffFiles(body map[string]any) map[string]string {
	out := map[string]string{}
	for _, raw := range body["files"].([]any) {
		file := raw.(map[string]any)
		out[file["name"].(string)] = file["content"].(string)
	}
	return out
}

func TestRunHandoffGivesPromptAndFilesWithTheLogTail(t *testing.T) {
	f := newRunFixture(t)
	f.allowPolicy(store.SendAny, false)
	id := f.failedHandoffRun()

	got := f.mustDo("GET", runPath(id, "/handoff"), nil, http.StatusOK)
	prompt := got["prompt"].(string)
	for _, want := range []string{"CannotPullContainerError for 10.1.2.3", "deploy line 300", "deploy line 101", "s1", "release", "deploy failed for s1"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if strings.Contains(prompt, "deploy line 100\n") {
		t.Error("only the last 200 log lines belong in the prompt")
	}
	files := handoffFiles(got)
	for _, name := range []string{"run.md", "steps.md", "failed-step-log.txt", "job.yaml", "services.md"} {
		if files[name] == "" {
			t.Errorf("file %s missing; got %v", name, reflect.ValueOf(files).MapKeys())
		}
	}
	if !strings.Contains(files["job.yaml"], "release") || !strings.Contains(files["services.md"], "s1") {
		t.Errorf("job.yaml %q services.md %q", files["job.yaml"], files["services.md"])
	}
	if got["truncated"] != false || got["headline"] == "" {
		t.Errorf("truncated %v headline %v", got["truncated"], got["headline"])
	}
}

func TestRunHandoffWithoutViewLogsLeavesLogsOut(t *testing.T) {
	f := newRunFixture(t)
	f.allowPolicy(store.SendAny, false)
	id := f.failedHandoffRun()

	noLogs := f.userWith("nologs", store.Grant{Action: "run"})
	code, got := f.get(noLogs, runPath(id, "/handoff"))
	if code != http.StatusOK {
		t.Fatalf("view only = %d, want 200", code)
	}
	prompt := got["prompt"].(string)
	if strings.Contains(prompt, "deploy line") || !strings.Contains(prompt, "view_logs") || !strings.Contains(prompt, "CannotPullContainerError") {
		t.Errorf("a person without view_logs gets no log, a note, and the failure:\n%s", prompt)
	}
	if _, ok := handoffFiles(got)["failed-step-log.txt"]; ok {
		t.Error("log file given without view_logs")
	}

	// Without view_inventory the definitions stay out too.
	if files := handoffFiles(got); files["job.yaml"] != "" || files["services.md"] != "" {
		t.Errorf("job and services given without view_inventory: %v", files)
	}

	withLogs := f.userWith("withlogs", store.Grant{Action: "view_logs", Label: "dev"})
	if code, got := f.get(withLogs, runPath(id, "/handoff")); code != http.StatusOK || !strings.Contains(got["prompt"].(string), "deploy line 300") {
		t.Errorf("with view_logs = %d", code)
	}
	if code, _ := f.get("", runPath(id, "/handoff")); code != http.StatusUnauthorized {
		t.Errorf("anonymous = %d, want 401", code)
	}
	if code, _ := f.get(f.adminToken, runPath(999999, "/handoff")); code != http.StatusNotFound {
		t.Errorf("unknown run = %d, want 404", code)
	}
}

func TestRunHandoffFollowsTheLabelsDataPolicy(t *testing.T) {
	f := newRunFixture(t)
	id := f.failedHandoffRun()

	f.allowPolicy(store.SendNone, true)
	got := f.mustDo("GET", runPath(id, "/handoff"), nil, http.StatusOK)
	all := got["prompt"].(string)
	for _, file := range handoffFiles(got) {
		all += file
	}
	for _, leaked := range []string{"CannotPullContainerError", "deploy line", "deploy failed for s1", "release.yaml"} {
		if strings.Contains(all, leaked) {
			t.Errorf("send none leaked %q", leaked)
		}
	}
	if !strings.Contains(all, "failed") || len(handoffFiles(got)) != 2 {
		t.Errorf("send none: want states in run.md and steps.md only, got %v", reflect.ValueOf(handoffFiles(got)).MapKeys())
	}

	_, raw := f.doRaw("GET", runPath(id, "/handoff"), f.adminToken, nil)
	if found := nullSlices(reflect.TypeFor[handoffView](), raw, ""); len(found) > 0 {
		t.Errorf("the handoff has null where a list belongs: %v", found)
	}

	f.allowPolicy(store.SendBedrockOnly, true)
	got = f.mustDo("GET", runPath(id, "/handoff"), nil, http.StatusOK)
	if prompt := got["prompt"].(string); strings.Contains(prompt, "10.1.2.3") || !strings.Contains(prompt, "ip-1") {
		t.Errorf("redact must mask the address:\n%s", prompt)
	}
}

func TestRunHandoffRefusedWhenItsSwitchIsOff(t *testing.T) {
	f := newRunFixture(t)
	id := f.failedHandoffRun()
	s := store.DefaultAssistantSettings()
	s.Policy.Default = store.LabelPolicy{Send: store.SendAny}
	s.Features.Off = []string{"claude_handoff"}
	if err := store.SaveAssistantSettings(context.Background(), f.pool, s); err != nil {
		t.Fatal(err)
	}
	code, body := f.get(f.adminToken, runPath(id, "/handoff"))
	errorBody, _ := body["error"].(map[string]any)
	if code != http.StatusForbidden || errorBody["code"] != "assistant_feature_off" {
		t.Fatalf("switch off = %d %v, want 403 assistant_feature_off, for everyone", code, body)
	}
}
