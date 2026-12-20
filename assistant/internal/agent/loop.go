package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	defaultMaxToolCalls = 12
	defaultMaxRounds    = 8
	defaultParallel     = 4
	defaultTimeout      = 120 * time.Second
	defaultMaxOutput    = 4096
	toolArgsLineMax     = 120

	proposeActionName = "propose_action"
	planSummaryTask   = "plan_summary"
	toolLimitResult   = "tool call limit reached"
	cutAtLengthLimit  = "(the answer was cut at the length limit)"
	paragraphBreak    = "\n\n"
	errorCodeRefusal  = "provider_refusal"
	errorCodeProvider = "provider_error"
	unknownToolResult = "unknown tool"
	invalidArgsPrefix = "invalid arguments: "
)

var errTurnTimeout = errors.New("turn time limit reached")

var riskLine = regexp.MustCompile(`^RISK: (low|medium|high): (.+)$`)

// Limits bound one turn. A zero field takes its default; MaxUnits zero means no limit on tokens.
type Limits struct {
	MaxUnits     int64
	MaxToolCalls int
	MaxRounds    int
	Parallel     int
	Timeout      time.Duration
}

// Loop is one configured agent loop. Tools is []tools.GuardedTool so a tool that skipped the data policy cannot be passed.
type Loop struct {
	Provider     provider.Provider
	ProviderName string
	Model        string
	System       string
	Tools        []tools.GuardedTool
	Cards        bool
	Limits       Limits
	MaxOutput    int
	// Task is the task name; only plan_summary has its first line read as a risk line.
	Task string
	// RequestID and Log let a provider failure be logged with the request it belongs to; a nil Log discards it.
	RequestID string
	Log       *slog.Logger
}

// Outcome is what a turn produced, as the conversation store keeps it.
type Outcome struct {
	Text      string
	ToolLines []wire.ToolLine
	Cites     []wire.Cite
	Cards     []wire.Card
	Risk      *wire.Risk
	Usage     wire.Usage
	Done      string
}

// Run runs one turn and always ends by emitting exactly one done event.
func (l Loop) Run(ctx context.Context, history []provider.Message, userText string, emit Emit) Outcome {
	limits := l.Limits
	if limits.MaxToolCalls <= 0 {
		limits.MaxToolCalls = defaultMaxToolCalls
	}
	if limits.MaxRounds <= 0 {
		limits.MaxRounds = defaultMaxRounds
	}
	if limits.Parallel <= 0 {
		limits.Parallel = defaultParallel
	}
	if limits.Timeout <= 0 {
		limits.Timeout = defaultTimeout
	}
	maxOutput := l.MaxOutput
	if maxOutput <= 0 {
		maxOutput = defaultMaxOutput
	}
	runCtx, cancel := context.WithTimeoutCause(ctx, limits.Timeout, errTurnTimeout)
	defer cancel()

	t := &turn{loop: l, limits: limits, maxOutput: maxOutput, ctx: runCtx, parent: ctx, emit: emit,
		known: map[string]wire.Cite{}, numbers: map[string]int{}, remembered: map[string]toolOutput{}}
	t.messages = append(append([]provider.Message{}, history...), provider.Message{
		Role: provider.RoleUser, Parts: []provider.Part{{Text: userText}},
	})
	t.offered, t.defs = l.offeredTools()
	t.run()
	return t.outcome
}

// offeredTools is the loop's tools, minus propose_action unless cards are allowed.
func (l Loop) offeredTools() (map[string]tools.GuardedTool, []provider.ToolDef) {
	offered := map[string]tools.GuardedTool{}
	var defs []provider.ToolDef
	for _, tool := range l.Tools {
		def := tool.Def()
		if def.Name == proposeActionName && !l.Cards {
			continue
		}
		offered[def.Name] = tool
		defs = append(defs, def)
	}
	return offered, defs
}

type turn struct {
	loop      Loop
	limits    Limits
	maxOutput int
	ctx       context.Context //nolint:containedctx // the turn's own deadline, read by every step
	parent    context.Context //nolint:containedctx // the caller's context, to tell a disconnect from the time limit
	emit      Emit

	offered map[string]tools.GuardedTool
	defs    []provider.ToolDef

	messages   []provider.Message
	outcome    Outcome
	units      int64
	toolCalls  int
	known      map[string]wire.Cite // handles of this turn's results
	numbers    map[string]int       // handle -> n
	remembered map[string]toolOutput
	risk       *riskFilter
	finished   bool
}

type toolOutput struct {
	content string
	status  tools.Status
	cites   map[string]wire.Cite
	card    *wire.Card
}

func (t *turn) send(name string, data any) { t.emit(wire.Event{Name: name, Data: data}) }

func (t *turn) finish(reason string) {
	if t.finished {
		return
	}
	t.finished = true
	t.outcome.Done = reason
	t.send(wire.EventDone, wire.Done{Reason: reason})
}

// say emits model text and keeps it in the outcome.
func (t *turn) say(text string) {
	if text == "" {
		return
	}
	t.outcome.Text += text
	t.send(wire.EventText, wire.Text{Delta: text})
}

// sayFixed emits a sentence the loop itself writes, set apart from the answer so far.
func (t *turn) sayFixed(sentence string) {
	if t.outcome.Text != "" {
		sentence = paragraphBreak + sentence
	}
	t.say(sentence)
}

func (t *turn) limit(reason, sentence string) {
	t.sayFixed(sentence)
	t.finish(reason)
}

func (t *turn) fail(code, message string) {
	t.send(wire.EventError, wire.ErrorEvent{Code: code, Message: message, Provider: t.loop.ProviderName})
}

// interrupted ends the turn when its context is over: a time limit is an answer, a disconnect is not.
func (t *turn) interrupted() bool {
	if t.ctx.Err() == nil {
		return false
	}
	if errors.Is(context.Cause(t.ctx), errTurnTimeout) && t.parent.Err() == nil {
		t.limit(wire.DoneLimitTime, LimitTime)
	} else {
		t.finish(wire.DoneError)
	}
	return true
}

// providerFailed ends the turn with the generic message the user sees and logs the real error for operators. The
// error text carries the provider's status and message, never the prompt or credentials.
func (t *turn) providerFailed(err error) {
	if t.interrupted() {
		return
	}
	detail := ""
	var perr *provider.Error
	if errors.As(err, &perr) {
		detail = perr.Detail
	}
	if log := t.loop.Log; log != nil {
		log.Error("provider call failed", "request_id", t.loop.RequestID, "provider", t.loop.ProviderName,
			"model", t.loop.Model, "error", err.Error(), "detail", detail)
	}
	message := upperFirst(providerWord(t.loop.ProviderName)) + " could not answer"
	if detail != "" {
		message += ": " + strings.TrimRight(detail, ". ") + "."
	} else {
		message += "."
	}
	t.fail(errorCodeProvider, message+" Try again.")
	t.finish(wire.DoneError)
}

func (t *turn) run() {
	for round := 1; ; round++ {
		if round > t.limits.MaxRounds {
			t.limit(wire.DoneLimitRounds, LimitRounds)
			return
		}
		if t.interrupted() {
			return
		}
		res := t.callModel(t.defs)
		if t.finished {
			return
		}
		if res.stop == provider.StopRefusal {
			t.fail(errorCodeRefusal, upperFirst(providerWord(t.loop.ProviderName))+" declined to answer this.")
			t.finish(wire.DoneRefusal)
			return
		}
		if res.stop == provider.StopMaxOutput {
			t.sayFixed(cutAtLengthLimit)
			t.finish(wire.DoneComplete)
			return
		}
		if len(res.calls) == 0 {
			t.finish(wire.DoneComplete)
			return
		}
		if t.limits.MaxUnits > 0 && t.units >= t.limits.MaxUnits {
			t.limit(wire.DoneLimitUnits, LimitUnits)
			return
		}
		t.messages = append(t.messages, provider.Message{Role: provider.RoleAssistant, Parts: res.parts})
		skipped := t.runBatch(res.calls)
		if t.interrupted() {
			return
		}
		if skipped {
			t.concludeWithoutTools()
			return
		}
	}
}

// concludeWithoutTools lets the model answer once more with no tools after the tool-call limit cut a batch short.
func (t *turn) concludeWithoutTools() {
	if t.interrupted() {
		return
	}
	res := t.callModel(nil)
	if t.finished {
		return
	}
	if res.stop == provider.StopRefusal {
		t.fail(errorCodeRefusal, upperFirst(providerWord(t.loop.ProviderName))+" declined to answer this.")
		t.finish(wire.DoneRefusal)
		return
	}
	t.limit(wire.DoneLimitToolCalls, LimitToolCalls)
}

type modelResult struct {
	parts []provider.Part
	calls []provider.ToolCall
	stop  provider.StopReason
}

// callModel makes one provider call, streams its text out, and reports an unusable stream by finishing the turn.
func (t *turn) callModel(defs []provider.ToolDef) modelResult {
	req := provider.Request{
		Model: t.loop.Model, System: t.loop.System, Messages: t.messages, Tools: defs, MaxOutput: t.maxOutput,
	}
	stream, err := t.loop.Provider.Stream(t.ctx, req)
	if err != nil {
		t.providerFailed(err)
		return modelResult{}
	}
	defer func() { _ = stream.Close() }()

	parser := newCiteParser(t.resolveHandle, t.say)
	if t.risk == nil {
		t.risk = &riskFilter{active: t.loop.Task == planSummaryTask, onRisk: func(level, note string) {
			t.outcome.Risk = &wire.Risk{Level: level, Note: note}
			t.send(wire.EventRisk, *t.outcome.Risk)
		}}
	}
	var res modelResult
	var usage provider.Usage
	var pendingText strings.Builder
	flushText := func() {
		if pendingText.Len() > 0 {
			res.parts = append(res.parts, provider.Part{Text: pendingText.String()})
			pendingText.Reset()
		}
	}
	for {
		ev, nextErr := stream.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			t.providerFailed(nextErr)
			return modelResult{}
		}
		switch ev.Kind {
		case provider.EventTextDelta:
			pendingText.WriteString(ev.Text)
			t.risk.Write(ev.Text, parser.Write)
		case provider.EventToolCall:
			if ev.ToolCall != nil {
				flushText()
				res.calls = append(res.calls, *ev.ToolCall)
				res.parts = append(res.parts, provider.Part{ToolCall: ev.ToolCall})
			}
		case provider.EventOpaque:
			if ev.Opaque != nil {
				flushText()
				res.parts = append(res.parts, provider.Part{Opaque: ev.Opaque})
			}
		case provider.EventUsage:
			usage.In += ev.Usage.In
			usage.Out += ev.Usage.Out
		case provider.EventStop:
			res.stop = ev.StopReason
		}
		if ev.Kind == provider.EventStop {
			break
		}
	}
	flushText()
	t.risk.Close(parser.Write)
	parser.Close()

	t.units += usage.In + usage.Out
	t.outcome.Usage.In += usage.In
	t.outcome.Usage.Out += usage.Out
	t.send(wire.EventUsage, wire.Usage{In: usage.In, Out: usage.Out})
	return res
}

// resolveHandle turns a handle of this turn's results into its [n] and emits its cite event the first time.
func (t *turn) resolveHandle(handle string) (string, bool) {
	cite, ok := t.known[handle]
	if !ok {
		return "", false
	}
	n, seen := t.numbers[handle]
	if !seen {
		n = len(t.numbers) + 1
		t.numbers[handle] = n
		cite.N = n
		t.outcome.Cites = append(t.outcome.Cites, cite)
		t.send(wire.EventCite, cite)
	}
	return "[" + strconv.Itoa(n) + "]", true
}

type callPlan struct {
	call   provider.ToolCall
	tool   tools.GuardedTool
	output toolOutput
	failed string // a reason that makes the call an error result without running it
	run    bool
}

// runBatch runs the calls of one reply and appends one user message with their results in call order.
// It reports whether the tool-call limit cut the batch short.
func (t *turn) runBatch(calls []provider.ToolCall) bool {
	plans := make([]*callPlan, len(calls))
	skipped := false
	for i, call := range calls {
		plan := &callPlan{call: call}
		plans[i] = plan
		t.toolCalls++
		tool, ok := t.offered[call.Name]
		switch {
		case t.toolCalls > t.limits.MaxToolCalls:
			plan.failed, skipped = toolLimitResult, true
		case !ok:
			plan.failed = unknownToolResult
		default:
			plan.tool = tool
			if err := validateArgs(tool.Def().Schema, call.Args); err != nil {
				plan.failed = invalidArgsPrefix + err.Error()
			} else if memo, hit := t.remembered[callKey(call)]; hit {
				plan.output = memo
			} else {
				plan.run = true
			}
		}
	}

	slots := make(chan struct{}, t.limits.Parallel)
	var wg sync.WaitGroup
	for _, plan := range plans {
		if !plan.run {
			continue
		}
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			content, cites, card, status := plan.tool.Run(t.ctx, plan.call.Args)
			plan.output = toolOutput{content: content, status: status, cites: cites, card: card}
		}()
	}
	wg.Wait()

	results := make([]provider.Part, 0, len(plans))
	for _, plan := range plans {
		out := plan.output
		if plan.failed != "" {
			out = toolOutput{content: plan.failed, status: tools.StatusError}
		}
		if plan.run && (out.status == tools.StatusDenied || out.status == tools.StatusPolicy) {
			t.remembered[callKey(plan.call)] = out
		}
		for handle, cite := range out.cites {
			t.known[handle] = cite
		}
		line := wire.ToolLine{Name: plan.call.Name, Args: argsLine(plan.call.Args), Status: string(out.status)}
		t.outcome.ToolLines = append(t.outcome.ToolLines, line)
		t.send(wire.EventTool, line)
		if out.card != nil && out.status == tools.StatusOK && plan.failed == "" {
			t.outcome.Cards = append(t.outcome.Cards, *out.card)
			t.send(wire.EventCard, *out.card)
		}
		results = append(results, provider.Part{ToolResult: &provider.ToolResult{
			CallID: plan.call.ID, Content: out.content, IsError: out.status == tools.StatusError,
		}})
	}
	t.messages = append(t.messages, provider.Message{Role: provider.RoleUser, Parts: results})
	return skipped
}

// callKey identifies a call by tool and arguments, whatever the spacing of the JSON.
func callKey(call provider.ToolCall) string {
	var plain any
	if err := json.Unmarshal(call.Args, &plain); err != nil {
		return call.Name + "\x00" + string(call.Args)
	}
	canonical, _ := json.Marshal(plain)
	return call.Name + "\x00" + string(canonical)
}

// argsLine renders arguments on one line for the tool event.
func argsLine(args json.RawMessage) string {
	text := strings.TrimSpace(string(args))
	if text == "" || text == "null" {
		return "{}"
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(text)); err == nil {
		text = compact.String()
	}
	text = strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(text)
	runes := []rune(text)
	if len(runes) > toolArgsLineMax {
		return string(runes[:toolArgsLineMax-1]) + "…"
	}
	return text
}

// riskFilter reads the first line of a plan summary: a well-formed RISK line becomes an event and leaves the text.
type riskFilter struct {
	active bool
	buf    string
	onRisk func(level, note string)
}

func (r *riskFilter) Write(delta string, out func(string)) {
	if !r.active {
		out(delta)
		return
	}
	r.buf += delta
	if i := strings.Index(r.buf, "\n"); i >= 0 {
		line, rest := r.buf[:i], r.buf[i+1:]
		r.release(line, "\n"+rest, rest, out)
		return
	}
	if !strings.HasPrefix("RISK: ", r.buf) && !strings.HasPrefix(r.buf, "RISK: ") {
		r.active = false
		out(r.buf)
		r.buf = ""
	}
}

// Close judges a first line that never got its newline. A model call that wrote no text leaves the filter
// waiting, because the risk line is the start of the first text of the turn, whichever call produces it.
func (r *riskFilter) Close(out func(string)) {
	if r.active && r.buf != "" {
		r.release(r.buf, "", "", out)
	}
}

func (r *riskFilter) release(line, afterLine, rest string, out func(string)) {
	r.active, r.buf = false, ""
	if m := riskLine.FindStringSubmatch(strings.TrimRight(line, "\r")); m != nil {
		r.onRisk(m[1], strings.TrimSpace(m[2]))
		out(rest)
		return
	}
	out(line + afterLine)
}

func providerWord(name string) string {
	switch name {
	case "bedrock":
		return "Bedrock"
	case "anthropic":
		return "the Anthropic API"
	case "openai":
		return "OpenAI"
	case "gemini":
		return "Gemini"
	case "fake":
		return "the test provider"
	}
	return "the provider"
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
