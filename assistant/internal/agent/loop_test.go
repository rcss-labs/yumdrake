package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/fake"
	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// ---- test doubles -------------------------------------------------------------------------------------------

type stubTool struct {
	name   string
	schema string
	run    func(ctx context.Context, args json.RawMessage) (tools.Result, tools.Status, error)
	runs   atomic.Int32
}

func (s *stubTool) Def() provider.ToolDef {
	schema := s.schema
	if schema == "" {
		schema = `{"type":"object","properties":{"id":{"type":"integer"}},"additionalProperties":false}`
	}
	return provider.ToolDef{Name: s.name, Description: s.name, Schema: json.RawMessage(schema)}
}

func (s *stubTool) Run(ctx context.Context, args json.RawMessage) (tools.Result, tools.Status, error) {
	s.runs.Add(1)
	if s.run != nil {
		return s.run(ctx, args)
	}
	return tools.Result{Rows: []tools.Row{{Fields: map[string]any{"ok": true}}}}, tools.StatusOK, nil
}

func guard() tools.Guard {
	return tools.Guard{Provider: "bedrock", Policy: wire.Policy{Default: wire.LabelPolicy{Send: "any"}}}
}

func guarded(list ...*stubTool) []tools.GuardedTool {
	all := make([]tools.Tool, len(list))
	for i, s := range list {
		all[i] = s
	}
	return tools.Guarded(all, guard())
}

type recorder struct {
	mu     sync.Mutex
	events []wire.Event
}

func (r *recorder) emit(e wire.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recorder) names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var names []string
	for _, e := range r.events {
		names = append(names, e.Name)
	}
	return names
}

func (r *recorder) all(name string) []wire.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []wire.Event
	for _, e := range r.events {
		if e.Name == name {
			out = append(out, e)
		}
	}
	return out
}

func (r *recorder) text() string {
	var b strings.Builder
	for _, e := range r.all(wire.EventText) {
		b.WriteString(e.Data.(wire.Text).Delta)
	}
	return b.String()
}

func (r *recorder) dump() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, _ := json.Marshal(r.events)
	return string(raw)
}

func text(s string) provider.Event { return provider.Event{Kind: provider.EventTextDelta, Text: s} }
func usage(in, out int64) provider.Event {
	return provider.Event{Kind: provider.EventUsage, Usage: provider.Usage{In: in, Out: out}}
}
func stop(r provider.StopReason) provider.Event {
	return provider.Event{Kind: provider.EventStop, StopReason: r}
}
func call(id, name, args string) provider.Event {
	return provider.Event{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{ID: id, Name: name, Args: json.RawMessage(args)}}
}

// callRound is a model reply that asks for tools.
func callRound(calls ...provider.Event) []provider.Event {
	out := append([]provider.Event{}, calls...)
	return append(out, usage(10, 5), stop(provider.StopToolUse))
}

// answer is a model reply that ends the turn with text.
func answer(parts ...string) []provider.Event {
	var out []provider.Event
	for _, p := range parts {
		out = append(out, text(p))
	}
	return append(out, usage(10, 5), stop(provider.StopEnd))
}

type setup struct {
	loop Loop
	fake *fake.Provider
	rec  *recorder
}

func newSetup(calls [][]provider.Event, list ...*stubTool) *setup {
	f := fake.New(fake.Scripts{Default: calls}, "")
	return &setup{
		loop: Loop{Provider: f, ProviderName: "bedrock", Model: "m", System: "sys", Tools: guarded(list...), Limits: Limits{MaxRounds: 30}},
		fake: f, rec: &recorder{},
	}
}

func (s *setup) run(userText string) Outcome {
	return s.loop.Run(context.Background(), nil, userText, s.rec.emit)
}

func requireOneDone(t *testing.T, rec *recorder, reason string) {
	t.Helper()
	dones := rec.all(wire.EventDone)
	if len(dones) != 1 {
		t.Fatalf("got %d done events, want exactly one: %v", len(dones), rec.names())
	}
	if got := dones[0].Data.(wire.Done).Reason; got != reason {
		t.Fatalf("done reason = %q, want %q (events %v)", got, reason, rec.names())
	}
	if last := rec.names()[len(rec.names())-1]; last != wire.EventDone {
		t.Fatalf("done is not the last event: %v", rec.names())
	}
}

func resultsOf(req provider.Request) []provider.ToolResult {
	last := req.Messages[len(req.Messages)-1]
	var out []provider.ToolResult
	for _, p := range last.Parts {
		if p.ToolResult != nil {
			out = append(out, *p.ToolResult)
		}
	}
	return out
}

// ---- the basic turns ----------------------------------------------------------------------------------------

func TestTextOnlyTurn(t *testing.T) {
	s := newSetup([][]provider.Event{answer("Hello ", "there.")})
	out := s.run("hi")
	if out.Text != "Hello there." || out.Done != wire.DoneComplete || out.Usage != (wire.Usage{In: 10, Out: 5}) {
		t.Fatalf("outcome = %+v", out)
	}
	requireOneDone(t, s.rec, wire.DoneComplete)
	req := s.fake.Requests()[0]
	if req.System != "sys" || req.Model != "m" || req.MaxOutput != 4096 {
		t.Fatalf("request = %+v", req)
	}
	if last := req.Messages[len(req.Messages)-1]; last.Role != provider.RoleUser || last.Parts[0].Text != "hi" {
		t.Fatalf("the user's text is not the last message: %+v", req.Messages)
	}
}

func TestToolThenAnswer(t *testing.T) {
	tool := &stubTool{name: "get_run"}
	s := newSetup([][]provider.Event{callRound(call("c1", "get_run", `{"id":7}`)), answer("done")}, tool)
	out := s.run("go")
	want := []string{wire.EventUsage, wire.EventTool, wire.EventText, wire.EventUsage, wire.EventDone}
	if !reflect.DeepEqual(s.rec.names(), want) {
		t.Fatalf("events = %v, want %v", s.rec.names(), want)
	}
	if tool.runs.Load() != 1 || len(out.ToolLines) != 1 || out.ToolLines[0] != (wire.ToolLine{Name: "get_run", Args: `{"id":7}`, Status: "ok"}) {
		t.Fatalf("tool lines = %+v", out.ToolLines)
	}
	requireOneDone(t, s.rec, wire.DoneComplete)
}

func TestParallelToolCallsRunTogetherAndReturnInOneMessage(t *testing.T) {
	var entered atomic.Int32
	barrier := make(chan struct{})
	var once sync.Once
	tool := &stubTool{name: "get_run", run: func(ctx context.Context, args json.RawMessage) (tools.Result, tools.Status, error) {
		if entered.Add(1) >= 2 {
			once.Do(func() { close(barrier) })
		}
		select {
		case <-barrier:
		case <-time.After(3 * time.Second):
			return tools.Result{}, tools.StatusOK, errors.New("tools did not run together")
		}
		return tools.Result{Rows: []tools.Row{{Fields: map[string]any{"args": string(args)}}}}, tools.StatusOK, nil
	}}
	s := newSetup([][]provider.Event{
		callRound(call("a", "get_run", `{"id":1}`), call("b", "get_run", `{"id":2}`), call("c", "get_run", `{"id":3}`)),
		answer("ok"),
	}, tool)
	s.run("go")
	reqs := s.fake.Requests()
	results := resultsOf(reqs[1])
	if len(results) != 3 {
		t.Fatalf("second request holds %d results, want 3 in one message", len(results))
	}
	for i, id := range []string{"a", "b", "c"} {
		if results[i].CallID != id || results[i].IsError {
			t.Fatalf("result %d = %+v, want call %s without error", i, results[i], id)
		}
	}
	if !strings.Contains(results[2].Content, `{\"id\":3}`) {
		t.Fatalf("result 3 does not belong to call 3: %s", results[2].Content)
	}
}

func TestAtMostFourAtOnce(t *testing.T) {
	var running, peak atomic.Int32
	tool := &stubTool{name: "get_run", run: func(ctx context.Context, args json.RawMessage) (tools.Result, tools.Status, error) {
		n := running.Add(1)
		for {
			old := peak.Load()
			if n <= old || peak.CompareAndSwap(old, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		running.Add(-1)
		return tools.Result{}, tools.StatusOK, nil
	}}
	var calls []provider.Event
	for i := 0; i < 6; i++ {
		calls = append(calls, call(fmt.Sprint("c", i), "get_run", `{"id":1}`))
	}
	s := newSetup([][]provider.Event{callRound(calls...), answer("ok")}, tool)
	s.run("go")
	if got := peak.Load(); got != 4 {
		t.Fatalf("peak concurrency = %d, want 4", got)
	}
}

// ---- limits -------------------------------------------------------------------------------------------------

func TestToolCallLimit(t *testing.T) {
	tool := &stubTool{name: "get_run"}
	var script [][]provider.Event
	for i := 0; i < 13; i++ {
		script = append(script, callRound(call(fmt.Sprint("c", i), "get_run", fmt.Sprintf(`{"id":%d}`, i))))
	}
	script = append(script, answer("Here is what I found."))
	s := newSetup(script, tool)
	out := s.run("go")
	if tool.runs.Load() != 12 {
		t.Fatalf("tool ran %d times, want 12", tool.runs.Load())
	}
	reqs := s.fake.Requests()
	if len(reqs) != 14 {
		t.Fatalf("%d model calls, want 14 (13 rounds and one without tools)", len(reqs))
	}
	if len(reqs[13].Tools) != 0 || len(reqs[12].Tools) == 0 {
		t.Fatalf("the concluding call must have no tools and the earlier ones must: %d, %d", len(reqs[13].Tools), len(reqs[12].Tools))
	}
	if r := resultsOf(reqs[13]); len(r) != 1 || !r[0].IsError || r[0].Content != "tool call limit reached" {
		t.Fatalf("the 13th call's result = %+v", r)
	}
	if !strings.HasSuffix(out.Text, LimitToolCalls) || !strings.Contains(out.Text, "Here is what I found.") {
		t.Fatalf("text = %q", out.Text)
	}
	requireOneDone(t, s.rec, wire.DoneLimitToolCalls)
}

func TestRoundLimit(t *testing.T) {
	tool := &stubTool{name: "get_run"}
	var script [][]provider.Event
	for i := 0; i < 5; i++ {
		script = append(script, callRound(call(fmt.Sprint("c", i), "get_run", fmt.Sprintf(`{"id":%d}`, i))))
	}
	s := newSetup(script, tool)
	s.loop.Limits.MaxRounds = 3
	out := s.run("go")
	if n := len(s.fake.Requests()); n != 3 {
		t.Fatalf("%d model calls, want 3", n)
	}
	if !strings.HasSuffix(out.Text, LimitRounds) {
		t.Fatalf("text = %q", out.Text)
	}
	requireOneDone(t, s.rec, wire.DoneLimitRounds)
}

func TestUnitLimit(t *testing.T) {
	tool := &stubTool{name: "get_run"}
	round := func(id string) []provider.Event {
		return []provider.Event{call(id, "get_run", `{"id":1}`), usage(400, 200), stop(provider.StopToolUse)}
	}
	s := newSetup([][]provider.Event{round("a"), round("b"), round("c")}, tool)
	s.loop.Limits.MaxUnits = 1000
	out := s.run("go")
	if n := len(s.fake.Requests()); n != 2 {
		t.Fatalf("%d model calls, want 2", n)
	}
	if tool.runs.Load() != 1 {
		t.Fatalf("tool ran %d times, want 1: the second batch must not run once the allowance is spent", tool.runs.Load())
	}
	if !strings.HasSuffix(out.Text, LimitUnits) || out.Usage != (wire.Usage{In: 800, Out: 400}) {
		t.Fatalf("outcome = %+v", out)
	}
	requireOneDone(t, s.rec, wire.DoneLimitUnits)
}

func TestTimeLimit(t *testing.T) {
	tool := &stubTool{name: "get_run", run: func(ctx context.Context, args json.RawMessage) (tools.Result, tools.Status, error) {
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
		return tools.Result{}, tools.StatusOK, nil
	}}
	s := newSetup([][]provider.Event{callRound(call("a", "get_run", `{"id":1}`)), answer("late")}, tool)
	s.loop.Limits.Timeout = 30 * time.Millisecond
	out := s.run("go")
	if !strings.HasSuffix(out.Text, LimitTime) || strings.Contains(out.Text, "late") {
		t.Fatalf("text = %q", out.Text)
	}
	requireOneDone(t, s.rec, wire.DoneLimitTime)
}

func TestACancelledCallerEndsWithErrorAndNoTimeSentence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := newSetup([][]provider.Event{answer("never")})
	out := s.loop.Run(ctx, nil, "go", s.rec.emit)
	if out.Done != wire.DoneError || strings.Contains(out.Text, "I stopped here") {
		t.Fatalf("outcome = %+v", out)
	}
	requireOneDone(t, s.rec, wire.DoneError)
}

// ---- denied and policy --------------------------------------------------------------------------------------

func TestDeniedIsShownNotRetried(t *testing.T) {
	tool := &stubTool{name: "get_run", run: func(context.Context, json.RawMessage) (tools.Result, tools.Status, error) {
		return tools.Result{Notes: []string{"not allowed"}}, tools.StatusDenied, nil
	}}
	s := newSetup([][]provider.Event{
		callRound(call("a", "get_run", `{"id":1}`)),
		callRound(call("b", "get_run", `{ "id": 1 }`)),
		answer("I may not read that."),
	}, tool)
	out := s.run("go")
	if tool.runs.Load() != 1 {
		t.Fatalf("tool ran %d times, want 1", tool.runs.Load())
	}
	lines := s.rec.all(wire.EventTool)
	if len(lines) != 2 || lines[0].Data.(wire.ToolLine).Status != "denied" || lines[1].Data.(wire.ToolLine).Status != "denied" {
		t.Fatalf("tool events = %+v", lines)
	}
	reqs := s.fake.Requests()
	first, second := resultsOf(reqs[1]), resultsOf(reqs[2])
	if first[0].Content != second[0].Content || !strings.Contains(second[0].Content, "not allowed") {
		t.Fatalf("the repeated call must get the same note: %q vs %q", first[0].Content, second[0].Content)
	}
	if len(out.ToolLines) != 2 {
		t.Fatalf("outcome tool lines = %+v", out.ToolLines)
	}
}

func TestADifferentArgumentIsNotRemembered(t *testing.T) {
	tool := &stubTool{name: "get_run", run: func(context.Context, json.RawMessage) (tools.Result, tools.Status, error) {
		return tools.Result{Notes: []string{"policy"}}, tools.StatusPolicy, nil
	}}
	s := newSetup([][]provider.Event{
		callRound(call("a", "get_run", `{"id":1}`)),
		callRound(call("b", "get_run", `{"id":2}`)),
		answer("ok"),
	}, tool)
	s.run("go")
	if tool.runs.Load() != 2 {
		t.Fatalf("tool ran %d times, want 2", tool.runs.Load())
	}
}

// ---- citations ----------------------------------------------------------------------------------------------

func logTool() *stubTool {
	return &stubTool{name: "get_run_log", run: func(context.Context, json.RawMessage) (tools.Result, tools.Status, error) {
		return tools.Result{Rows: []tools.Row{
			{Handles: []string{"log:4812:3:77"}, Fields: map[string]any{"text": "connection refused by db"}},
			{Handles: []string{"run:9"}, Fields: map[string]any{"job": "deploy", "state": "failed"}},
		}}, tools.StatusOK, nil
	}}
}

func TestCitationOfAKnownHandle(t *testing.T) {
	s := newSetup([][]provider.Event{
		callRound(call("a", "get_run_log", `{"id":1}`)),
		answer("It failed at start-up [[log:4812:3:77]]."),
	}, logTool())
	out := s.run("why")
	if !strings.HasSuffix(out.Text, "It failed at start-up [1].") {
		t.Fatalf("text = %q", out.Text)
	}
	cites := s.rec.all(wire.EventCite)
	if len(cites) != 1 {
		t.Fatalf("%d cite events, want 1", len(cites))
	}
	c := cites[0].Data.(wire.Cite)
	if c.N != 1 || c.Handle != "log:4812:3:77" || c.Quote != "connection refused by db" || c.RunID != 4812 {
		t.Fatalf("cite = %+v", c)
	}
	if len(out.Cites) != 1 {
		t.Fatalf("outcome cites = %+v", out.Cites)
	}
}

func TestCitationWithAnUnknownHandleIsDropped(t *testing.T) {
	s := newSetup([][]provider.Event{
		callRound(call("a", "get_run_log", `{"id":1}`)),
		answer("It failed [[log:1:1:1]]."),
	}, logTool())
	out := s.run("why")
	if !strings.HasSuffix(out.Text, "It failed.") || len(s.rec.all(wire.EventCite)) != 0 {
		t.Fatalf("text = %q, cites = %d", out.Text, len(s.rec.all(wire.EventCite)))
	}
}

func TestCitingBeforeAnyToolRanDropsEvenARealLookingHandle(t *testing.T) {
	s := newSetup([][]provider.Event{answer("Guess [[log:4812:3:77]].")}, logTool())
	out := s.run("why")
	if out.Text != "Guess." || len(out.Cites) != 0 {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestSameHandleSameNumber(t *testing.T) {
	s := newSetup([][]provider.Event{
		callRound(call("a", "get_run_log", `{"id":1}`)),
		answer("A [[log:4812:3:77]], B [[run:9]], C [[log:4812:3:77]]."),
	}, logTool())
	out := s.run("why")
	if !strings.HasSuffix(out.Text, "A [1], B [2], C [1].") {
		t.Fatalf("text = %q", out.Text)
	}
	if n := len(s.rec.all(wire.EventCite)); n != 2 {
		t.Fatalf("%d cite events, want 2", n)
	}
}

func TestCitationMarkersSplitAcrossDeltasInALoopTurn(t *testing.T) {
	const whole = "Start-up failed [[log:4812:3:77]] and more."
	for i := 0; i <= len(whole); i++ {
		s := newSetup([][]provider.Event{
			callRound(call("a", "get_run_log", `{"id":1}`)),
			answer(whole[:i], whole[i:]),
		}, logTool())
		out := s.run("why")
		if !strings.HasSuffix(out.Text, "Start-up failed [1] and more.") || len(s.rec.all(wire.EventCite)) != 1 {
			t.Fatalf("split at %d: text %q, cites %d", i, out.Text, len(s.rec.all(wire.EventCite)))
		}
	}
}

func TestUnclosedMarkerIsDropped(t *testing.T) {
	s := newSetup([][]provider.Event{answer("The cause [[run:9")})
	out := s.run("why")
	if out.Text != "The cause" {
		t.Fatalf("text = %q", out.Text)
	}
}

func TestOverlongMarkerIsFlushed(t *testing.T) {
	long := strings.Repeat("x", 400)
	s := newSetup([][]provider.Event{answer("a [[" + long + "]] b")})
	out := s.run("why")
	if out.Text != "a [["+long+"]] b" {
		t.Fatalf("text = %q", out.Text)
	}
}

// ---- cards, tool subset, bad calls --------------------------------------------------------------------------

func proposeTool() *stubTool {
	return &stubTool{name: "propose_action", schema: `{"type":"object","properties":{"kind":{"type":"string","enum":["run","cancel"]},"reason":{"type":"string"}},"required":["kind","reason"],"additionalProperties":false}`,
		run: func(context.Context, json.RawMessage) (tools.Result, tools.Status, error) {
			return proposalResult(), tools.StatusOK, nil
		}}
}

// proposalResult is the result propose_action gives, built the way the real tool builds it.
func proposalResult() tools.Result {
	real := tools.Subset(tools.All(tools.Deps{}), []string{"propose_action"})
	res, _, err := real[0].Run(context.Background(), json.RawMessage(`{"kind":"cancel","run_id":5,"reason":"stuck"}`))
	if err != nil {
		panic(err)
	}
	return res
}

func TestCardOnlyWhenAllowed(t *testing.T) {
	script := [][]provider.Event{callRound(call("a", "propose_action", `{"kind":"cancel","reason":"stuck"}`)), answer("ok")}

	off := newSetup(script, proposeTool(), &stubTool{name: "get_run"})
	off.loop.Cards = false
	off.run("go")
	for _, def := range off.fake.Requests()[0].Tools {
		if def.Name == "propose_action" {
			t.Fatal("propose_action offered with Cards false")
		}
	}
	if r := resultsOf(off.fake.Requests()[1]); len(r) != 1 || !r[0].IsError {
		t.Fatalf("a call to a tool that was not offered must be an error result: %+v", r)
	}
	if len(off.rec.all(wire.EventCard)) != 0 {
		t.Fatal("card emitted with Cards false")
	}

	on := newSetup(script, proposeTool())
	on.loop.Cards = true
	out := on.run("go")
	cards := on.rec.all(wire.EventCard)
	if len(cards) != 1 || cards[0].Data.(wire.Card).Kind != "cancel" || len(out.Cards) != 1 {
		t.Fatalf("cards = %+v, outcome %+v", cards, out.Cards)
	}
	found := false
	for _, def := range on.fake.Requests()[0].Tools {
		found = found || def.Name == "propose_action"
	}
	if !found {
		t.Fatal("propose_action not offered with Cards true")
	}
}

func TestToolSubsetIsWhatThePlanSays(t *testing.T) {
	s := newSetup([][]provider.Event{answer("hi")}, &stubTool{name: "a"}, &stubTool{name: "b"})
	s.run("go")
	var names []string
	for _, def := range s.fake.Requests()[0].Tools {
		names = append(names, def.Name)
	}
	if !reflect.DeepEqual(names, []string{"a", "b"}) {
		t.Fatalf("tools = %v", names)
	}
}

func TestUnknownToolAndBadArgumentsAreReturnedAsErrors(t *testing.T) {
	tool := &stubTool{name: "get_run"}
	s := newSetup([][]provider.Event{
		callRound(call("a", "nope", `{}`), call("b", "get_run", `{"id":"seven"}`)),
		answer("sorry"),
	}, tool)
	s.run("go")
	if tool.runs.Load() != 0 {
		t.Fatal("a tool ran for an unknown name or bad arguments")
	}
	r := resultsOf(s.fake.Requests()[1])
	if len(r) != 2 || !r[0].IsError || !r[1].IsError {
		t.Fatalf("results = %+v", r)
	}
	if strings.Contains(r[1].Content, "seven") {
		t.Fatalf("the error repeats the argument value: %q", r[1].Content)
	}
	for _, line := range s.rec.all(wire.EventTool) {
		if line.Data.(wire.ToolLine).Status != "error" {
			t.Fatalf("tool event = %+v", line)
		}
	}
}

func TestToolArgumentsAreClippedToOneLine(t *testing.T) {
	tool := &stubTool{name: "search", schema: `{"type":"object","properties":{"q":{"type":"string"}},"additionalProperties":false}`}
	args := `{"q":"` + strings.Repeat("é", 300) + `"}`
	s := newSetup([][]provider.Event{callRound(call("a", "search", args)), answer("ok")}, tool)
	s.run("go")
	got := s.rec.all(wire.EventTool)[0].Data.(wire.ToolLine).Args
	if n := len([]rune(got)); n > 120 || strings.Contains(got, "\n") {
		t.Fatalf("args line has %d characters: %q", n, got)
	}
}

// ---- risk line ----------------------------------------------------------------------------------------------

func TestRiskLine(t *testing.T) {
	cases := []struct {
		name, task string
		deltas     []string
		wantRisk   *wire.Risk
		wantText   string
	}{
		{"present", "plan_summary", []string{"RISK: medium: scales billing from 2 to 6.\nIt changes things."},
			&wire.Risk{Level: "medium", Note: "scales billing from 2 to 6."}, "It changes things."},
		{"split across deltas", "plan_summary", []string{"RI", "SK: low: tiny", " change.\n", "Body."},
			&wire.Risk{Level: "low", Note: "tiny change."}, "Body."},
		{"absent", "plan_summary", []string{"Nothing unusual here.\nSecond line."}, nil, "Nothing unusual here.\nSecond line."},
		{"malformed level", "plan_summary", []string{"RISK: severe: no.\nBody."}, nil, "RISK: severe: no.\nBody."},
		{"only a first line", "plan_summary", []string{"RISK: high: drops a table."},
			&wire.Risk{Level: "high", Note: "drops a table."}, ""},
		{"another task", "ask", []string{"RISK: low: not a plan.\nBody."}, nil, "RISK: low: not a plan.\nBody."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newSetup([][]provider.Event{answer(c.deltas...)})
			s.loop.Task = c.task
			out := s.run("go")
			if !reflect.DeepEqual(out.Risk, c.wantRisk) || out.Text != c.wantText {
				t.Fatalf("risk = %+v text = %q, want %+v %q", out.Risk, out.Text, c.wantRisk, c.wantText)
			}
			if got := len(s.rec.all(wire.EventRisk)); (c.wantRisk == nil) != (got == 0) {
				t.Fatalf("%d risk events", got)
			}
			if s.rec.text() != out.Text {
				t.Fatalf("streamed text %q differs from outcome %q", s.rec.text(), out.Text)
			}
		})
	}
}

// ---- stop reasons -------------------------------------------------------------------------------------------

func TestRefusalNamesTheProvider(t *testing.T) {
	for name, want := range map[string]string{"bedrock": "Bedrock declined to answer this.", "anthropic": "The Anthropic API declined to answer this."} {
		s := newSetup([][]provider.Event{{text("partial"), stop(provider.StopRefusal)}})
		s.loop.ProviderName = name
		s.run("go")
		errs := s.rec.all(wire.EventError)
		if len(errs) != 1 {
			t.Fatalf("%d error events", len(errs))
		}
		e := errs[0].Data.(wire.ErrorEvent)
		if e.Code != "provider_refusal" || e.Provider != name || e.Message != want {
			t.Fatalf("error = %+v", e)
		}
		requireOneDone(t, s.rec, wire.DoneRefusal)
	}
}

type failingProvider struct {
	openErr, streamErr error
}

func (f failingProvider) Stream(context.Context, provider.Request) (provider.Stream, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	return &failingStream{err: f.streamErr}, nil
}

type failingStream struct {
	err  error
	sent bool
}

func (s *failingStream) Next() (provider.Event, error) {
	if !s.sent {
		s.sent = true
		return text("hello"), nil
	}
	return provider.Event{}, s.err
}
func (s *failingStream) Close() error { return nil }

func TestProviderErrorShowsNoInternals(t *testing.T) {
	inner := errors.New("secret-internal-detail")
	for name, p := range map[string]failingProvider{
		"open":   {openErr: &provider.Error{Provider: "bedrock", Status: 500, Err: inner}},
		"stream": {streamErr: fmt.Errorf("wrapped: %w", inner)},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{}
			l := Loop{Provider: p, ProviderName: "bedrock", Model: "m"}
			out := l.Run(context.Background(), nil, "go", rec.emit)
			if strings.Contains(rec.dump(), "secret-internal-detail") || strings.Contains(out.Text, "secret") {
				t.Fatalf("internals leaked: %s", rec.dump())
			}
			errs := rec.all(wire.EventError)
			if len(errs) != 1 || errs[0].Data.(wire.ErrorEvent).Message != "Bedrock could not answer. Try again." || errs[0].Data.(wire.ErrorEvent).Code != "provider_error" {
				t.Fatalf("errors = %+v", errs)
			}
			requireOneDone(t, rec, wire.DoneError)
		})
	}
}

func TestMaxOutputEndsCompleteWithANote(t *testing.T) {
	s := newSetup([][]provider.Event{{text("Half an answ"), usage(1, 1), stop(provider.StopMaxOutput)}})
	out := s.run("go")
	if !strings.HasSuffix(out.Text, "(the answer was cut at the length limit)") || !strings.HasPrefix(out.Text, "Half an answ") {
		t.Fatalf("text = %q", out.Text)
	}
	requireOneDone(t, s.rec, wire.DoneComplete)
}

// ---- construction and bookkeeping ---------------------------------------------------------------------------

func TestLoopAcceptsOnlyGuardedTools(t *testing.T) {
	field, ok := reflect.TypeOf(Loop{}).FieldByName("Tools")
	if !ok || field.Type != reflect.TypeOf([]tools.GuardedTool(nil)) {
		t.Fatalf("Loop.Tools has type %v, want []tools.GuardedTool", field.Type)
	}
}

func TestUsageAfterEveryModelCall(t *testing.T) {
	s := newSetup([][]provider.Event{
		{call("a", "get_run", `{"id":1}`), usage(100, 20), stop(provider.StopToolUse)},
		{text("ok"), usage(130, 7), stop(provider.StopEnd)},
	}, &stubTool{name: "get_run"})
	out := s.run("go")
	events := s.rec.all(wire.EventUsage)
	if len(events) != 2 || events[0].Data.(wire.Usage) != (wire.Usage{In: 100, Out: 20}) || events[1].Data.(wire.Usage) != (wire.Usage{In: 130, Out: 7}) {
		t.Fatalf("usage events = %+v", events)
	}
	if out.Usage != (wire.Usage{In: 230, Out: 27}) {
		t.Fatalf("outcome usage = %+v", out.Usage)
	}
}

func TestOpaquePartsAreReplayedWithinTheTurnAndNotReturned(t *testing.T) {
	opaque := &provider.Opaque{Provider: "bedrock", Data: json.RawMessage(`{"thinking":"hmm"}`)}
	s := newSetup([][]provider.Event{
		{{Kind: provider.EventOpaque, Opaque: opaque}, text("Checking."), call("a", "get_run", `{"id":1}`), usage(1, 1), stop(provider.StopToolUse)},
		answer("done"),
	}, &stubTool{name: "get_run"})
	out := s.run("go")
	msgs := s.fake.Requests()[1].Messages
	assistant := msgs[len(msgs)-2]
	if assistant.Role != provider.RoleAssistant || len(assistant.Parts) != 3 ||
		assistant.Parts[0].Opaque == nil || string(assistant.Parts[0].Opaque.Data) != `{"thinking":"hmm"}` ||
		assistant.Parts[1].Text != "Checking." || assistant.Parts[2].ToolCall == nil {
		t.Fatalf("assistant message = %+v", assistant)
	}
	if strings.Contains(fmt.Sprintf("%+v", out), "thinking") {
		t.Fatalf("outcome carries the opaque part: %+v", out)
	}
}

func TestHistoryComesFirst(t *testing.T) {
	s := newSetup([][]provider.Event{answer("ok")})
	history := []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "earlier"}}},
		{Role: provider.RoleAssistant, Parts: []provider.Part{{Text: "reply"}}},
	}
	s.loop.Run(context.Background(), history, "now", s.rec.emit)
	msgs := s.fake.Requests()[0].Messages
	if len(msgs) != 3 || msgs[0].Parts[0].Text != "earlier" || msgs[2].Parts[0].Text != "now" {
		t.Fatalf("messages = %+v", msgs)
	}
}

func TestExactlyOneDone(t *testing.T) {
	scenarios := map[string]func() (*setup, string){
		"text": func() (*setup, string) { return newSetup([][]provider.Event{answer("a")}), wire.DoneComplete },
		"refusal": func() (*setup, string) {
			return newSetup([][]provider.Event{{stop(provider.StopRefusal)}}), wire.DoneRefusal
		},
		"rounds": func() (*setup, string) {
			s := newSetup([][]provider.Event{callRound(call("a", "get_run", `{"id":1}`)), callRound(call("b", "get_run", `{"id":1}`))}, &stubTool{name: "get_run"})
			s.loop.Limits.MaxRounds = 1
			return s, wire.DoneLimitRounds
		},
		"tool limit": func() (*setup, string) {
			s := newSetup([][]provider.Event{callRound(call("a", "get_run", `{"id":1}`), call("b", "get_run", `{"id":2}`)), answer("x")}, &stubTool{name: "get_run"})
			s.loop.Limits.MaxToolCalls = 1
			return s, wire.DoneLimitToolCalls
		},
	}
	for name, make := range scenarios {
		t.Run(name, func(t *testing.T) {
			s, want := make()
			out := s.run("go")
			requireOneDone(t, s.rec, want)
			if out.Done != want {
				t.Fatalf("outcome done = %q", out.Done)
			}
		})
	}
}

func TestRiskLineAfterToolOnlyCall(t *testing.T) {
	cases := []struct {
		name     string
		second   string
		wantRisk *wire.Risk
		wantText string
	}{
		{"risk line in the later call", "RISK: medium: reason\nBody.",
			&wire.Risk{Level: "medium", Note: "reason"}, "Body."},
		{"no risk line in the later call", "Nothing unusual.\nSecond line.", nil, "Nothing unusual.\nSecond line."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tool := &stubTool{name: "get_plan"}
			s := newSetup([][]provider.Event{callRound(call("p1", "get_plan", `{}`)), answer(c.second)}, tool)
			s.loop.Task = "plan_summary"
			out := s.run("go")
			if !reflect.DeepEqual(out.Risk, c.wantRisk) || out.Text != c.wantText {
				t.Fatalf("risk = %+v text = %q, want %+v %q", out.Risk, out.Text, c.wantRisk, c.wantText)
			}
			if got := len(s.rec.all(wire.EventRisk)); (c.wantRisk == nil) != (got == 0) {
				t.Fatalf("%d risk events", got)
			}
			if s.rec.text() != out.Text {
				t.Fatalf("streamed text %q differs from outcome %q", s.rec.text(), out.Text)
			}
		})
	}
}

// The provider's reason (Detail, already masked by the provider) is shown and logged, so a failure says why.
func TestProviderErrorShowsTheReason(t *testing.T) {
	perr := &provider.Error{Provider: "bedrock", Status: 400, Err: errors.New("the API answered 400"),
		Detail: "Too many strict tools (22). The maximum is 20."}
	for name, p := range map[string]failingProvider{
		"open":   {openErr: perr},
		"stream": {streamErr: fmt.Errorf("wrapped: %w", perr)},
	} {
		t.Run(name, func(t *testing.T) {
			rec := &recorder{}
			var buf strings.Builder
			l := Loop{Provider: p, ProviderName: "bedrock", Model: "m", Log: slog.New(slog.NewTextHandler(&buf, nil))}
			l.Run(context.Background(), nil, "go", rec.emit)
			errs := rec.all(wire.EventError)
			want := "Bedrock could not answer: Too many strict tools (22). The maximum is 20. Try again."
			if len(errs) != 1 || errs[0].Data.(wire.ErrorEvent).Message != want {
				t.Fatalf("errors = %+v, want message %q", errs, want)
			}
			if !strings.Contains(buf.String(), "Too many strict tools (22)") {
				t.Errorf("log lacks the reason: %s", buf.String())
			}
		})
	}
}

func TestProviderErrorIsLogged(t *testing.T) {
	inner := errors.New("ValidationException: tools.2.custom is not supported")
	for name, p := range map[string]failingProvider{
		"open":   {openErr: &provider.Error{Provider: "bedrock", Status: 400, Err: inner}},
		"stream": {streamErr: fmt.Errorf("wrapped: %w", inner)},
	} {
		t.Run(name, func(t *testing.T) {
			var buf strings.Builder
			l := Loop{Provider: p, ProviderName: "bedrock", Model: "m-1", RequestID: "req-7",
				Log: slog.New(slog.NewTextHandler(&buf, nil))}
			l.Run(context.Background(), nil, "tell me secret-prompt-text", (&recorder{}).emit)
			line := buf.String()
			for _, want := range []string{"level=ERROR", "request_id=req-7", "provider=bedrock", "model=m-1", "ValidationException"} {
				if !strings.Contains(line, want) {
					t.Errorf("log lacks %q: %s", want, line)
				}
			}
			if strings.Contains(line, "secret-prompt-text") {
				t.Errorf("log carries prompt content: %s", line)
			}
		})
	}
}
