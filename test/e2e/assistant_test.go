//go:build e2e

package e2e

// End-to-end proof of the assistant across both services. The orchestrator runs in-process as in the other
// tests; the assistant is the real binary (built from the assistant module and run as a process) with the fake
// provider, which replays the scripts the test writes and records every request it receives. A recording reverse
// proxy sits between the assistant and the orchestrator so the delegated token can be observed from outside.

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/test/e2e/assistantproc"
	"github.com/rcss-labs/yumdrake/test/e2e/fakeslack"
)

const (
	assistantDatabasePassword = "assistant e2e database passphrase 1"
	// failingLogLine is what the fake ecs-deploy step logs for a version containing "fail".
	failingLogLine = "tasks started but the target group reports unhealthy"
)

func TestMain(m *testing.M) {
	code := m.Run()
	assistantproc.Cleanup()
	os.Exit(code)
}

// ---- the fake provider's scripts (the JSON of assistant/internal/provider/fake) ----

const (
	kindText     = 1
	kindToolCall = 2
	kindUsage    = 4
	kindStop     = 5
)

type scriptUsage struct{ In, Out int64 }

type scriptToolCall struct {
	ID   string
	Name string
	Args json.RawMessage
}

type scriptEvent struct {
	Kind       int
	Text       string          `json:",omitempty"`
	ToolCall   *scriptToolCall `json:",omitempty"`
	Usage      *scriptUsage    `json:",omitempty"`
	StopReason string          `json:",omitempty"`
}

type scriptEntry struct {
	Match string          `json:"match"`
	Calls [][]scriptEvent `json:"calls"`
}

// callTools is one model round that calls tools: each pair is a tool name and its arguments.
func callTools(calls ...[2]any) []scriptEvent {
	var events []scriptEvent
	for i, call := range calls {
		args, err := json.Marshal(call[1])
		if err != nil {
			panic(err)
		}
		events = append(events, scriptEvent{Kind: kindToolCall, ToolCall: &scriptToolCall{ID: fmt.Sprintf("call-%d", i+1), Name: call[0].(string), Args: args}})
	}
	return append(events, scriptEvent{Kind: kindUsage, Usage: &scriptUsage{In: 100, Out: 20}}, scriptEvent{Kind: kindStop, StopReason: "tool_use"})
}

// answerWith is the closing round: some text and the end of the answer.
func answerWith(text string) []scriptEvent {
	return []scriptEvent{
		{Kind: kindText, Text: text},
		{Kind: kindUsage, Usage: &scriptUsage{In: 150, Out: 40}},
		{Kind: kindStop, StopReason: "end"},
	}
}

// ---- the stack ----

type assistantStack struct {
	t          *testing.T
	g          *governanceStack
	addr       string
	proxy      *tokenRecorder
	recordPath string
	proc       *assistantproc.Process
	sharedKey  string
}

// startAssistantOrchestrator starts the orchestrator that has the assistant configured at an address where the
// assistant is not listening yet, and the recording proxy the assistant will reach the orchestrator through.
func startAssistantOrchestrator(t *testing.T) *assistantStack {
	t.Helper()
	keyBytes := make([]byte, 20)
	if _, err := rand.Read(keyBytes); err != nil {
		t.Fatalf("generate the shared key: %v", err)
	}
	a := &assistantStack{t: t, addr: freeAddr(t), sharedKey: hex.EncodeToString(keyBytes), recordPath: filepath.Join(t.TempDir(), "provider-requests.jsonl")}

	slack := fakeslack.New(slackTestToken)
	t.Cleanup(slack.Close)
	s := startEngine(t, engineOpts{
		governance: true,
		orchestratorEnv: map[string]string{
			"YUMDRAKE_SLACK_API_URL":        slack.URL(),
			"YUMDRAKE_NOTIFY_INTERVAL":      "200ms",
			"YUMDRAKE_ASSISTANT_URL":        "http://" + a.addr,
			"YUMDRAKE_ASSISTANT_SHARED_KEY": a.sharedKey,
			"YUMDRAKE_ASSISTANT_ALLOW_FAKE": "true",
		},
	})
	a.g = &governanceStack{engineStack: s, slack: slack}
	a.g.admin = caller{t: t, base: s.api.base, session: s.api.session}
	a.g.admin.expect(http.StatusOK, "", http.MethodPut, "/api/v1/admin/slack", map[string]string{"token": slackTestToken})
	a.g.requester = a.g.addPerson("requester", "Deployers", [2]string{"run", "dev"}, [2]string{"run", "prod"})
	a.g.approver = a.g.addPerson("approver", "Approvers", [2]string{"approve", "prod"})
	a.proxy = startTokenRecorder(t, s.api.base)
	return a
}

// start runs the assistant with the scripts (written now, because they name run ids), after the migrations the
// orchestrator ran gave the assistant role its schema, and sets the role's password the way the migrate command does.
func (a *assistantStack) start(scripts []scriptEntry, defaultCalls [][]scriptEvent) {
	t := a.t
	t.Helper()
	raw, err := json.Marshal(map[string]any{"scripts": scripts, "default": defaultCalls})
	if err != nil {
		t.Fatalf("encode the scripts: %v", err)
	}
	scriptsPath := filepath.Join(t.TempDir(), "scripts.json")
	if err := os.WriteFile(scriptsPath, raw, 0o600); err != nil {
		t.Fatalf("write the scripts: %v", err)
	}
	if err := db.SetServicePasswords(t.Context(), a.g.databaseURL, "", "", config.Secret(assistantDatabasePassword)); err != nil {
		t.Fatalf("set the assistant role's password: %v", err)
	}
	a.proc = assistantproc.Start(t, a.addr, map[string]string{
		"YUMDRAKE_ASSISTANT_HTTP_ADDR":        a.addr,
		"YUMDRAKE_ASSISTANT_DATABASE_URL":     a.assistantDatabaseURL(),
		"YUMDRAKE_ORCHESTRATOR_URL":           a.proxy.URL,
		"YUMDRAKE_ASSISTANT_SHARED_KEY":       a.sharedKey,
		"YUMDRAKE_ASSISTANT_MIGRATE_ON_START": "true",
		"YUMDRAKE_ASSISTANT_ALLOW_FAKE":       "true",
		"YUMDRAKE_ASSISTANT_FAKE_SCRIPTS":     scriptsPath,
		"YUMDRAKE_ASSISTANT_FAKE_RECORD":      a.recordPath,
		"YUMDRAKE_LOG_LEVEL":                  "debug",
	})
}

// assistantDatabaseURL is the test database as the assistant's own role sees it.
func (a *assistantStack) assistantDatabaseURL() string {
	u, err := url.Parse(a.g.databaseURL)
	if err != nil {
		a.t.Fatalf("parse the database URL: %v", err)
	}
	u.User = url.UserPassword(db.AssistantRole, assistantDatabasePassword)
	return u.String()
}

// configure stores the assistant's settings through the administrator's API, with the fake provider.
func (a *assistantStack) configure(level string, policy store.AssistantPolicy) {
	a.t.Helper()
	settings := store.DefaultAssistantSettings()
	settings.Enabled = true
	settings.Level = level
	settings.Provider = store.ProviderFake
	settings.Models = store.AssistantModels{Fast: "fake-fast", Deep: "fake-deep"}
	settings.Prices = store.AssistantPrices{Fast: store.AssistantPrice{In: 1, Out: 5}, Deep: store.AssistantPrice{In: 3, Out: 15}}
	settings.Policy = policy
	a.g.admin.expect(http.StatusOK, "", http.MethodPut, "/api/v1/admin/assistant", settings)
}

// policyHidingProd is the policy of the mixed-label tests: prod stays with Bedrock, dev may go anywhere.
func policyHidingProd() store.AssistantPolicy {
	return store.AssistantPolicy{
		Default: store.LabelPolicy{Send: store.SendBedrockOnly, Redact: true},
		Labels: map[string]store.LabelPolicy{
			"prod": {Send: store.SendBedrockOnly, Redact: true},
			"dev":  {Send: store.SendAny},
		},
	}
}

// person is someone who may use the assistant on the labels and read their logs, and start dev runs.
func (a *assistantStack) person(name string, labels ...string) caller {
	var grants [][2]string
	for _, label := range labels {
		grants = append(grants, [2]string{"use_assistant", label}, [2]string{"view_logs", label})
	}
	grants = append(grants, [2]string{"run", "dev"})
	return a.g.addPerson(name, name+"-group", grants...)
}

// failedRun starts a run of b1 in env with a version the fake deploy fails, approves it when it must wait, and
// waits until it has failed.
func (a *assistantStack) failedRun(env string) int64 {
	t := a.t
	t.Helper()
	g := a.g
	requester := g.requester // may run dev and prod; the approver may approve prod
	var created struct {
		ID int64 `json:"id"`
	}
	requester.expect(http.StatusCreated, "", http.MethodPost, fmt.Sprintf("/api/v1/jobs/%d/runs", g.jobID),
		map[string]any{"environment": env, "selection": selection("v1.0.0-fail", "b1"), "start": true}).decode(t, "created run", &created)
	if env == "env-prod" {
		g.waitRun(created.ID, "waiting_approval")
		manifest := g.view(requester, created.ID).ManifestID
		g.approver.expect(http.StatusOK, "", http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/approve", created.ID), map[string]string{"manifest_id": manifest})
	}
	if got := g.waitRun(created.ID, "partially_succeeded", "failed", "succeeded", "invalidated"); got.State != "partially_succeeded" && got.State != "failed" {
		t.Fatalf("run %d ended %s (%s), want a run with a failed service", created.ID, got.State, got.EndReason)
	}
	return created.ID
}

// failureLine finds the log line of the run's failure, as the orchestrator stores it.
func (a *assistantStack) failureLine(runID int64) logLine {
	a.t.Helper()
	for _, line := range a.g.fullLog(runID) {
		if strings.Contains(line.Text, failingLogLine) {
			return line
		}
	}
	a.t.Fatalf("run %d has no log line %q", runID, failingLogLine)
	return logLine{}
}

// ---- the recording proxy ----

type observedCall struct {
	token  string
	path   string
	status int
}

// tokenRecorder forwards the assistant's calls to the orchestrator and remembers each call's bearer token, path
// and status.
type tokenRecorder struct {
	URL   string
	mu    sync.Mutex
	calls []observedCall
}

func startTokenRecorder(t *testing.T, orchestrator string) *tokenRecorder {
	t.Helper()
	target, err := url.Parse(orchestrator)
	if err != nil {
		t.Fatalf("parse the orchestrator URL: %v", err)
	}
	rec := &tokenRecorder{}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(resp *http.Response) error {
		token := strings.TrimPrefix(resp.Request.Header.Get("Authorization"), "Bearer ")
		rec.mu.Lock()
		rec.calls = append(rec.calls, observedCall{token: token, path: resp.Request.URL.Path, status: resp.StatusCode})
		rec.mu.Unlock()
		return nil
	}
	addr := freeAddr(t)
	server := &http.Server{Addr: addr, Handler: proxy, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.ListenAndServe() }()
	t.Cleanup(func() { _ = server.Close() })
	rec.URL = "http://" + addr
	waitFor(t, "the recording proxy to listen", func() bool {
		resp, err := http.Get(rec.URL + "/readyz") //nolint:gosec,noctx // local test server
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return true
	})
	return rec
}

// bearerTokens are the distinct non-empty tokens the assistant presented.
func (r *tokenRecorder) bearerTokens() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	var tokens []string
	for _, call := range r.calls {
		if call.token != "" && !seen[call.token] {
			seen[call.token] = true
			tokens = append(tokens, call.token)
		}
	}
	return tokens
}

// answeredOK reports whether the orchestrator accepted a call with the token.
func (r *tokenRecorder) answeredOK(token string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, call := range r.calls {
		if call.token == token && call.status == http.StatusOK {
			return true
		}
	}
	return false
}

// ---- the person's side: the stream and the records ----

type streamEvent struct {
	name string
	data string
}

func parseStream(body []byte) []streamEvent {
	var events []streamEvent
	for _, block := range strings.Split(strings.ReplaceAll(string(body), "\r\n", "\n"), "\n\n") {
		var event streamEvent
		var data []string
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event:"):
				event.name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			}
		}
		if event.name != "" {
			event.data = strings.Join(data, "\n")
			events = append(events, event)
		}
	}
	return events
}

func eventsNamed(events []streamEvent, name string) []streamEvent {
	var out []streamEvent
	for _, event := range events {
		if event.name == name {
			out = append(out, event)
		}
	}
	return out
}

func eventNames(events []streamEvent) string {
	names := make([]string, len(events))
	for i, event := range events {
		names[i] = event.name
	}
	return strings.Join(names, ",")
}

// ask has the person ask the assistant and returns the whole stream; the answer must be a 200.
func (a *assistantStack) ask(who caller, task, message string, page map[string]any) []streamEvent {
	a.t.Helper()
	got := who.expect(http.StatusOK, "", http.MethodPost, "/api/v1/assistant/chat", map[string]any{"task": task, "message": message, "context": page})
	return parseStream(got.body)
}

// toolStatuses is the status of each tool line of the stream, in order.
func toolStatuses(t *testing.T, events []streamEvent) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, event := range eventsNamed(events, "tool") {
		var line struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(event.data), &line); err != nil {
			t.Fatalf("decode a tool event: %v", err)
		}
		out[line.Name] = line.Status
	}
	return out
}

func (a *assistantStack) providerRecord() string {
	a.t.Helper()
	raw, err := os.ReadFile(a.recordPath)
	if err != nil {
		a.t.Fatalf("read the fake provider's record: %v", err)
	}
	return string(raw)
}

// toolResultContents are the contents of every tool result the provider was handed, in order.
func (a *assistantStack) toolResultContents() []string {
	a.t.Helper()
	var contents []string
	for _, line := range strings.Split(strings.TrimSpace(a.providerRecord()), "\n") {
		var request struct {
			Messages []struct {
				Parts []struct {
					ToolResult *struct{ Content string }
				}
			}
		}
		if err := json.Unmarshal([]byte(line), &request); err != nil {
			a.t.Fatalf("decode a recorded provider request: %v", err)
		}
		for _, message := range request.Messages {
			for _, part := range message.Parts {
				if part.ToolResult != nil {
					contents = append(contents, part.ToolResult.Content)
				}
			}
		}
	}
	return contents
}

type auditRow struct {
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	Detail     json.RawMessage `json:"detail"`
}

// auditRows lists the audit entries of one action.
func (a *assistantStack) auditRows(action string) (rows []auditRow, raw []byte) {
	a.t.Helper()
	got := a.g.admin.expect(http.StatusOK, "", http.MethodGet, "/api/v1/admin/audit?limit=200&action="+action, nil)
	var page struct {
		Entries []auditRow `json:"entries"`
	}
	got.decode(a.t, "audit", &page)
	return page.Entries, got.body
}

func (r auditRow) routeAndRun() (route string, runID int64) {
	var detail struct {
		Route string `json:"route"`
		RunID int64  `json:"run_id"`
	}
	_ = json.Unmarshal(r.Detail, &detail)
	return detail.Route, detail.RunID
}

// ---- the tests ----

func TestExplainAFailedRunAcrossBothServices(t *testing.T) {
	a := startAssistantOrchestrator(t)
	runID := a.failedRun("env-a")
	line := a.failureLine(runID)
	const question = "explain-e1: why did the dev run fail?"
	handle := fmt.Sprintf("log:%d:%d:%d", runID, line.LegID, line.Seq)
	a.start([]scriptEntry{{Match: question, Calls: [][]scriptEvent{
		callTools(
			[2]any{"get_run", map[string]any{"run_id": runID}},
			[2]any{"get_run_log", map[string]any{"run_id": runID, "level": "error"}},
		),
		answerWith("The deploy failed because the health checks failed [[" + handle + "]]."),
	}}}, nil)
	person := a.person("explainer", "dev")
	other := a.person("bystander", "dev")
	a.configure(store.LevelExplain, policyHidingProd())

	events := a.ask(person, "explain_failure", question, map[string]any{"page": "run", "run_id": runID})

	names := eventNames(events)
	if !strings.HasPrefix(names, "meta,") || !strings.HasSuffix(names, ",done") {
		t.Fatalf("stream = %s, want it to open with meta and end with done", names)
	}
	if tools := eventsNamed(events, "tool"); len(tools) != 2 {
		t.Fatalf("stream = %s, want two tool events", names)
	}
	for name, status := range toolStatuses(t, events) {
		if status != "ok" {
			t.Errorf("tool %s status = %q, want ok", name, status)
		}
	}
	if len(eventsNamed(events, "text")) == 0 || len(eventsNamed(events, "usage")) == 0 {
		t.Fatalf("stream = %s, want text and usage events", names)
	}
	cites := eventsNamed(events, "cite")
	if len(cites) != 1 {
		t.Fatalf("stream = %s, want one cite", names)
	}
	var cite struct {
		N     int    `json:"n"`
		Kind  string `json:"kind"`
		Quote string `json:"quote"`
		RunID int64  `json:"run_id"`
		Seq   int64  `json:"seq"`
	}
	if err := json.Unmarshal([]byte(cites[0].data), &cite); err != nil {
		t.Fatalf("decode the cite: %v", err)
	}
	if cite.Kind != "log" || cite.RunID != runID || cite.Seq != line.Seq || cite.Quote != line.Text {
		t.Errorf("cite = %+v, want the log line %d of run %d with its text", cite, line.Seq, runID)
	}
	var done struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(events[len(events)-1].data), &done); err != nil || done.Reason != "complete" {
		t.Errorf("done = %q (%v), want reason complete", events[len(events)-1].data, err)
	}
	var answer strings.Builder
	for _, event := range eventsNamed(events, "text") {
		var text struct {
			Delta string `json:"delta"`
		}
		_ = json.Unmarshal([]byte(event.data), &text)
		answer.WriteString(text.Delta)
	}
	if !strings.Contains(answer.String(), "[1]") || strings.Contains(answer.String(), "[[") {
		t.Errorf("answer = %q, want the marker turned into [1]", answer.String())
	}

	asks, _ := a.auditRows("assistant.ask")
	if len(asks) != 1 {
		t.Fatalf("assistant.ask rows = %d, want 1", len(asks))
	}
	reads, _ := a.auditRows("assistant.read")
	logReads, runReads := 0, 0
	for _, row := range reads {
		route, readRun := row.routeAndRun()
		if readRun != runID {
			t.Errorf("an assistant.read row names run %d, want %d", readRun, runID)
		}
		switch route {
		case "GET /api/v1/runs/{id}/log":
			logReads++
		case "GET /api/v1/runs/{id}":
			runReads++
		default:
			t.Errorf("an assistant.read row has route %q, want only the two reads of the script", route)
		}
	}
	if logReads != 1 || runReads < 1 {
		t.Errorf("assistant.read rows: %d of the log, %d of the run; want one of the log and at least one of the run", logReads, runReads)
	}

	var mine, theirs struct {
		Conversations []struct {
			ID string `json:"id"`
		} `json:"conversations"`
	}
	person.expect(http.StatusOK, "", http.MethodGet, "/api/v1/assistant/conversations", nil).decode(t, "conversations", &mine)
	other.expect(http.StatusOK, "", http.MethodGet, "/api/v1/assistant/conversations", nil).decode(t, "conversations", &theirs)
	if len(mine.Conversations) != 1 {
		t.Errorf("the asker lists %d conversations, want 1", len(mine.Conversations))
	}
	if len(theirs.Conversations) != 0 {
		t.Errorf("another person lists %d conversations, want 0", len(theirs.Conversations))
	}
}

func TestMixedLabelListHidesProdRowsFromAnExternalProvider(t *testing.T) {
	a := startAssistantOrchestrator(t)
	devRun := a.failedRun("env-a")
	prodRun := a.failedRun("env-prod")
	const question = "mixed-e1: list the recent runs"
	a.start([]scriptEntry{{Match: question, Calls: [][]scriptEvent{
		callTools([2]any{"list_runs", map[string]any{}}),
		answerWith("Here are the runs you may share."),
	}}}, nil)
	person := a.person("lister", "dev", "prod")
	a.configure(store.LevelExplain, policyHidingProd())

	events := a.ask(person, "ask", question, map[string]any{"page": "overview"})

	if got := toolStatuses(t, events)["list_runs"]; got != "ok" {
		t.Fatalf("list_runs line status = %q, want ok; stream = %s", got, eventNames(events))
	}
	contents := a.toolResultContents()
	if len(contents) != 1 {
		t.Fatalf("the provider got %d tool results, want 1", len(contents))
	}
	var result struct {
		Rows []struct {
			Handles []string `json:"handles"`
		} `json:"rows"`
		Hidden []struct {
			Label string `json:"label"`
			Count int    `json:"count"`
		} `json:"hidden"`
		Notes []string `json:"notes"`
	}
	if err := json.Unmarshal([]byte(contents[0]), &result); err != nil {
		t.Fatalf("decode the tool result the provider got: %v", err)
	}
	seenDev := false
	for _, row := range result.Rows {
		for _, handle := range row.Handles {
			switch handle {
			case fmt.Sprintf("run:%d", prodRun):
				t.Errorf("the provider was handed prod run %d", prodRun)
			case fmt.Sprintf("run:%d", devRun):
				seenDev = true
			}
		}
	}
	if !seenDev {
		t.Errorf("the provider was not handed dev run %d: %s", devRun, contents[0])
	}
	if len(result.Hidden) != 1 || result.Hidden[0].Label != "prod" || result.Hidden[0].Count != 1 {
		t.Errorf("hidden = %+v, want one prod row", result.Hidden)
	}
	if !strings.Contains(strings.Join(result.Notes, "\n"), "hidden") {
		t.Errorf("notes = %q, want a note saying rows are hidden", result.Notes)
	}
}

func TestProdRunIsRefusedAtTheSource(t *testing.T) {
	a := startAssistantOrchestrator(t)
	prodRun := a.failedRun("env-prod")
	if a.failureLine(prodRun).Text == "" {
		t.Fatal("the prod run has no failure line to protect")
	}
	const question = "prodlog-e1: what does the prod log say?"
	a.start([]scriptEntry{{Match: question, Calls: [][]scriptEvent{
		callTools([2]any{"get_run_log", map[string]any{"run_id": prodRun}}),
		answerWith("I may not read that log."),
	}}}, nil)
	person := a.person("prodreader", "dev", "prod")
	a.configure(store.LevelExplain, policyHidingProd())

	events := a.ask(person, "ask", question, map[string]any{"page": "overview"})

	if got := toolStatuses(t, events)["get_run_log"]; got != "policy" {
		t.Errorf("get_run_log line status = %q, want policy; stream = %s", got, eventNames(events))
	}
	reads, _ := a.auditRows("assistant.read")
	for _, row := range reads {
		if _, runID := row.routeAndRun(); runID == prodRun {
			t.Errorf("an assistant.read row exists for prod run %d, which the policy refused", prodRun)
		}
	}
	if record := a.providerRecord(); strings.Contains(record, failingLogLine) {
		t.Error("the provider was handed text of the prod log")
	}
}

func TestCardToViaAssistantAcrossBothServices(t *testing.T) {
	a := startAssistantOrchestrator(t)
	failed := a.failedRun("env-a")
	const question = "card-e1: please rerun what failed"
	a.start([]scriptEntry{{Match: question, Calls: [][]scriptEvent{
		callTools([2]any{"propose_action", map[string]any{"kind": "rerun_failed", "run_id": failed, "reason": "The failed service can be run again."}}),
		answerWith("I drew a card to run it again."),
	}}}, nil)
	person := a.person("confirmer", "dev")
	a.configure(store.LevelSuggest, policyHidingProd())

	events := a.ask(person, "ask", question, map[string]any{"page": "run", "run_id": failed})

	cards := eventsNamed(events, "card")
	if len(cards) != 1 {
		t.Fatalf("stream = %s, want one card", eventNames(events))
	}
	var card struct {
		ID   string `json:"id"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal([]byte(cards[0].data), &card); err != nil || card.ID == "" || card.Kind != "rerun_failed" {
		t.Fatalf("card = %q (%v), want a rerun_failed card with an id", cards[0].data, err)
	}

	// The web sends the confirmation with the person's own session and the card's id in a header.
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/v1/runs/%d/rerun-failed", a.g.api.base, failed), strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("build the confirmation: %v", err)
	}
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: person.session})
	req.Header.Set("Origin", a.g.api.base)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Yumdrake-Assistant-Card", card.ID)
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("confirm the card: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("rerun-failed with the card = %d, want 201", resp.StatusCode)
	}
	var created struct {
		ID  int64  `json:"id"`
		Via string `json:"via"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode the new run: %v", err)
	}
	if created.ID == 0 || created.ID == failed || created.Via != "assistant" {
		t.Errorf("new run = %+v, want a different run with via assistant", created)
	}
	if got := a.g.view(person, created.ID); got.ID != created.ID {
		t.Errorf("the new run reads back as %d", got.ID)
	}
}

func TestAssistantSeesOnlyItsSchema(t *testing.T) {
	a := startAssistantOrchestrator(t)
	a.start(nil, nil)

	ctx := t.Context()
	conn, err := pgx.Connect(ctx, a.assistantDatabaseURL())
	if err != nil {
		t.Fatalf("connect as the assistant's role: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	var tables int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'assistant'`).Scan(&tables); err != nil {
		t.Fatalf("list the assistant schema: %v", err)
	}
	if tables == 0 {
		t.Fatal("the assistant's role sees no table of its own schema; the refusals below would prove nothing")
	}
	for _, table := range []string{"public.users", "public.runs", "public.audit_log", "public.instance_settings"} {
		_, err := conn.Exec(ctx, "SELECT 1 FROM "+table+" LIMIT 1")
		var pgErr *pgconn.PgError
		if err == nil {
			t.Errorf("the assistant's role can read %s", table)
		} else if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("reading %s failed with %v, want permission denied (42501)", table, err)
		}
	}
}

func TestTheTokenIsDeadAfterTheAnswer(t *testing.T) {
	a := startAssistantOrchestrator(t)
	runID := a.failedRun("env-a")
	const question = "token-e1: read the run"
	a.start([]scriptEntry{{Match: question, Calls: [][]scriptEvent{
		callTools([2]any{"get_run", map[string]any{"run_id": runID}}),
		answerWith("Read."),
	}}}, nil)
	person := a.person("tokenholder", "dev")
	a.configure(store.LevelExplain, policyHidingProd())

	a.ask(person, "ask", question, map[string]any{"page": "run", "run_id": runID})

	tokens := a.proxy.bearerTokens()
	if len(tokens) != 1 {
		t.Fatalf("the assistant presented %d distinct tokens, want 1", len(tokens))
	}
	token := tokens[0]
	if !a.proxy.answeredOK(token) {
		t.Fatal("the token never worked during the turn; its death after it would prove nothing")
	}
	anonymous := caller{t: t, base: a.g.api.base, token: token}
	anonymous.expect(http.StatusUnauthorized, "unauthorized", http.MethodGet, fmt.Sprintf("/api/v1/runs/%d", runID), nil)

	if strings.Contains(a.proc.Logs(), token) {
		t.Error("the delegated token is in the assistant's log")
	}
	if strings.Contains(a.proc.Logs(), a.sharedKey) {
		t.Error("the shared key is in the assistant's log")
	}
	if strings.Contains(a.providerRecord(), token) {
		t.Error("the delegated token reached the provider")
	}
	_, auditBody := a.auditRows("assistant.read")
	if bytes.Contains(auditBody, []byte(token)) {
		t.Error("the delegated token is in the audit log")
	}
}

// TestEnvelopeGoldenIsSharedByBothModules: each module's own test checks its side of the golden file (in
// internal/assistantproxy and assistant/internal/wire); this checks they are one file.
func TestEnvelopeGoldenIsSharedByBothModules(t *testing.T) {
	orchestratorSide, err := os.ReadFile("testdata/assistant/envelope.golden.json")
	if err != nil {
		t.Fatalf("read the orchestrator side's golden envelope: %v", err)
	}
	assistantSide, err := os.ReadFile("../../assistant/internal/wire/testdata/envelope.golden.json")
	if err != nil {
		t.Fatalf("read the assistant side's golden envelope: %v", err)
	}
	if !bytes.Equal(orchestratorSide, assistantSide) {
		t.Fatal("the two golden envelope files differ; change both together")
	}
}

// TestCatalogueGoldenIsSharedByBothModules: the assistant's router test checks its side against the plans; the
// orchestrator's feature catalogue is checked against the other copy.
func TestCatalogueGoldenIsSharedByBothModules(t *testing.T) {
	orchestratorSide, err := os.ReadFile("testdata/assistant/catalogue.golden.json")
	if err != nil {
		t.Fatalf("read the orchestrator side's golden catalogue: %v", err)
	}
	assistantSide, err := os.ReadFile("../../assistant/internal/wire/testdata/catalogue.golden.json")
	if err != nil {
		t.Fatalf("read the assistant side's golden catalogue: %v", err)
	}
	if !bytes.Equal(orchestratorSide, assistantSide) {
		t.Fatal("the two golden catalogue files differ; change both together")
	}
}

// TestDigestGoldenIsSharedByBothModules: each module's own test checks its side of the golden digest request (in
// internal/assistantproxy and assistant/internal/wire); this checks they are one file.
func TestDigestGoldenIsSharedByBothModules(t *testing.T) {
	orchestratorSide, err := os.ReadFile("testdata/assistant/digest.golden.json")
	if err != nil {
		t.Fatalf("read the orchestrator side's golden digest request: %v", err)
	}
	assistantSide, err := os.ReadFile("../../assistant/internal/wire/testdata/digest.golden.json")
	if err != nil {
		t.Fatalf("read the assistant side's golden digest request: %v", err)
	}
	if !bytes.Equal(orchestratorSide, assistantSide) {
		t.Fatal("the two golden digest request files differ; change both together")
	}
}

// TestPaletteGoldenIsSharedByBothModules: each module's own test checks its side of the golden palette and price
// requests and results (in internal/assistantproxy and assistant/internal/wire); this checks they are one file each.
func TestPaletteGoldenIsSharedByBothModules(t *testing.T) {
	pairs := [][2]string{
		{"testdata/assistant/palette.golden.json", "../../assistant/internal/wire/testdata/palette.golden.json"},
		{"testdata/assistant/palette_result.golden.json", "../../assistant/internal/wire/testdata/palette_result.golden.json"},
		{"testdata/assistant/prices.golden.json", "../../assistant/internal/wire/testdata/prices.golden.json"},
		{"testdata/assistant/prices_result.golden.json", "../../assistant/internal/wire/testdata/prices_result.golden.json"},
		{"testdata/assistant/conversation.golden.json", "../../assistant/internal/wire/testdata/conversation.golden.json"},
	}
	for _, pair := range pairs {
		orchestratorSide, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatalf("read the orchestrator side's golden file %s: %v", pair[0], err)
		}
		assistantSide, err := os.ReadFile(pair[1])
		if err != nil {
			t.Fatalf("read the assistant side's golden file %s: %v", pair[1], err)
		}
		if !bytes.Equal(orchestratorSide, assistantSide) {
			t.Fatalf("the two golden files %s and %s differ; change both together", pair[0], pair[1])
		}
	}
}
