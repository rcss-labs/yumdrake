// Package turn runs one assistant turn inside its conversation: it redacts what the model may see, restores real
// names for the owner, runs the agent loop and stores placeholders, never evidence.
package turn

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/agent"
	"github.com/rcss-labs/yumdrake/assistant/internal/convo"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
	"github.com/rcss-labs/yumdrake/assistant/internal/router"
	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	titleMaxRunes   = 80
	persistTimeout  = 10 * time.Second
	noAnswerPrefix  = "(no answer: "
	notFoundMessage = "That conversation is gone."
)

// Providers opens the model provider of a turn; the provider registry implements it.
type Providers interface {
	For(ctx context.Context, name, model string, config map[string]string) (provider.Provider, error)
}

// APIFactory builds the orchestrator API client that holds the delegated token for one turn.
type APIFactory func(token string) (tools.APIClient, error)

// Service runs turns; it implements agent.Runner.
type Service struct {
	Store     convo.Store
	Providers Providers
	API       APIFactory
	Docs      tools.DocSearcher
	Now       func() time.Time
	Log       *slog.Logger
}

var _ agent.Runner = (*Service)(nil)

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Run runs one turn. It always ends the stream itself (one done event) and returns nil unless it cannot say so.
func (s *Service) Run(ctx context.Context, e wire.Envelope, emit agent.Emit) error {
	plan, err := router.Plan(e.Task)
	if err != nil {
		failTurn(emit, e, "bad_request", "That kind of question is not supported.")
		return nil
	}
	plan, turnedOff := withoutDisabled(plan, e.DisabledTools)
	api, err := s.API(e.DelegatedToken)
	if err != nil {
		s.log().Error("api client", "request_id", e.RequestID, "user_id", e.User.ID)
		failTurn(emit, e, "internal", "The assistant could not read your data.")
		return nil
	}
	labels := tools.NewLabelLookup(api)
	started := s.now()

	var (
		conv    convo.Conversation
		stored  []convo.Message
		entries []redact.Entry
	)
	existing := e.ConversationID != nil
	if existing {
		conv, stored, entries, err = s.Store.Get(ctx, e.User.ID, *e.ConversationID)
		if errors.Is(err, convo.ErrNotFound) {
			failTurn(emit, e, "not_found", notFoundMessage)
			return nil
		}
		if err != nil {
			s.log().Error("read conversation", "request_id", e.RequestID, "user_id", e.User.ID)
			failTurn(emit, e, "internal", "The assistant failed while answering.")
			return nil
		}
	}

	rd := redact.New(entries)
	seen := &tools.LabelSet{}
	guard := tools.Guard{Policy: e.Policy, Provider: e.Provider, Redactor: rd, Seen: seen}
	if existing {
		if message, refused := followUpRefusal(guard, e.Provider, conv); refused {
			failTurn(emit, e, "data_policy", message)
			return nil
		}
	}
	contextLabels := pageLabels(ctx, labels, e.Context)
	seen.Add(contextLabels...)
	message := guard.Text(e.Message, contextLabels...)
	page := e.Context
	page.Environment = guard.Text(page.Environment, contextLabels...)

	manifest := ""
	if e.Task == "plan_summary" && !existing && e.Context.RunID != 0 {
		manifest = readManifest(ctx, api, e.Context.RunID)
		if manifest != "" && s.replayPlanSummary(ctx, e, manifest, emit) {
			return nil
		}
	}

	if !existing {
		conv = convo.Conversation{
			ID: newID(), UserID: e.User.ID, Task: e.Task, Title: titleOf(message),
			Context: contextJSON(page, manifest), Provider: e.Provider, CreatedAt: s.now(), UpdatedAt: s.now(),
		}
		if err := s.Store.Create(ctx, conv); err != nil {
			s.log().Error("create conversation", "request_id", e.RequestID, "user_id", e.User.ID)
			failTurn(emit, e, "internal", "The assistant failed while answering.")
			return nil
		}
	}

	out := &ownerStream{emit: emit, rd: rd, restorer: NewRestorer(rd)}
	out.send(wire.EventMeta, wire.Meta{RequestID: e.RequestID, ConversationID: conv.ID, Provider: e.Provider, Model: e.Model})

	outcome := s.runLoop(ctx, e, plan, guard, api, labels, buildHistory(stored), pageLine(page)+turnedOffLine(turnedOff)+message, out)
	s.persist(ctx, e, conv.ID, rd, message, seen.Labels(), outcome, out, started)
	out.finish(outcome.Done)
	s.log().Info("turn finished", "request_id", e.RequestID, "user_id", e.User.ID, "task", e.Task,
		"provider", e.Provider, "done", outcome.Done)
	return nil
}

// providerWords names providers for the person; an unlisted provider is shown by its id.
var providerWords = map[string]string{"bedrock": "Amazon Bedrock", "openai": "OpenAI", "anthropic": "Anthropic", "gemini": "Gemini"}

func providerWord(name string) string {
	if word, ok := providerWords[name]; ok {
		return word
	}
	return name
}

// followUpRefusal says why a stored conversation may not continue: it must stay on the provider it started with, and
// every label its turns touched must still allow that provider. Nothing is sent anywhere when it refuses.
func followUpRefusal(guard tools.Guard, providerName string, conv convo.Conversation) (string, bool) {
	if conv.Provider != providerName {
		return "This conversation used " + providerWord(conv.Provider) + ". Start a new conversation.", true
	}
	for _, label := range conv.Labels {
		if !guard.Allows(label) {
			return "This conversation includes data from " + displayLabel(label) + " that may no longer go to " +
				providerWord(providerName) + ". Start a new conversation.", true
		}
	}
	return "", false
}

func displayLabel(label string) string {
	if label == tools.UnknownLabel {
		return "an unlabelled environment"
	}
	return label
}

// runLoop sets up the provider and the guarded tools and runs the loop. A setup failure is an error outcome.
func (s *Service) runLoop(ctx context.Context, e wire.Envelope, plan agent.TaskPlan, guard tools.Guard, api tools.APIClient,
	labels tools.LabelLookup, history []provider.Message, userText string, out *ownerStream) agent.Outcome {
	system, ok := agent.SystemPrompt(e.Task)
	if !ok {
		out.send(wire.EventError, wire.ErrorEvent{Code: "bad_request", Message: "That kind of question is not supported."})
		return agent.Outcome{Done: wire.DoneError}
	}
	prov, err := s.Providers.For(ctx, e.Provider, e.Model, e.ProviderConfig)
	if err != nil {
		out.send(wire.EventError, wire.ErrorEvent{Code: "provider_error", Message: "The provider is not available. Check its settings.", Provider: e.Provider})
		return agent.Outcome{Done: wire.DoneError}
	}
	deps := tools.Deps{API: api, Docs: s.Docs, Labels: labels}
	loop := agent.Loop{
		Provider: prov, ProviderName: e.Provider, Model: e.Model, System: system,
		Tools: tools.Guarded(tools.Subset(tools.All(deps), plan.Tools), guard),
		Cards: e.Cards, Task: e.Task, RequestID: e.RequestID, Log: s.log(),
		Limits: agent.Limits{MaxUnits: e.Limits.MaxUnits, MaxToolCalls: e.Limits.MaxToolCalls},
	}
	// The loop's own done is held back by out until the turn is stored.
	return loop.Run(ctx, history, userText, out.forward)
}

// persist stores the turn in one Append: the redacted message, the assistant message with placeholders and the map.
func (s *Service) persist(ctx context.Context, e wire.Envelope, id string, rd redact.Redactor, message string,
	labels []string, outcome agent.Outcome, out *ownerStream, started time.Time) {
	now := s.now()
	userRow, _ := json.Marshal(storedUser{Text: message})
	answer := storedAnswer(rd, outcome)
	answer.RequestID, answer.Model = e.RequestID, e.Model
	answer.Units = outcome.Usage.In + outcome.Usage.Out
	answer.Seconds = int(math.Round(now.Sub(started).Seconds()))
	assistantRow, _ := json.Marshal(answer)
	msgs := []convo.Message{
		{Role: "user", Content: userRow, CreatedAt: now},
		{Role: "assistant", Content: assistantRow, CreatedAt: now},
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
	defer cancel()
	if err := s.Store.Append(saveCtx, e.User.ID, id, msgs, rd.Entries(), labels, now); err != nil {
		s.log().Error("store turn", "request_id", e.RequestID, "user_id", e.User.ID, "conversation_id", id)
		out.send(wire.EventError, wire.ErrorEvent{Code: "internal", Message: "This answer could not be saved."})
	}
}

// storedAnswer is the assistant row of an outcome: placeholders as the model wrote them, credentials stripped as a
// last guard, and a one-line note when the turn ended in failure before any text.
func storedAnswer(rd redact.Redactor, o agent.Outcome) storedAssistant {
	row := storedAssistant{
		Text: rd.Credentials(o.Text), Tools: []wire.StoredToolLine{}, Citations: []wire.Cite{}, Cards: []wire.Card{}, Risk: o.Risk,
	}
	if row.Text == "" && (o.Done == wire.DoneError || o.Done == wire.DoneRefusal || o.Done == "") {
		reason := o.Done
		if reason == "" {
			reason = wire.DoneError
		}
		row.Text = noAnswerPrefix + reason + ")"
	}
	for _, line := range o.ToolLines {
		row.Tools = append(row.Tools, wire.StoredToolLine{Name: line.Name, Args: rd.Credentials(line.Args), Status: line.Status})
	}
	for _, cite := range o.Cites {
		cite.Quote = rd.Credentials(cite.Quote)
		row.Citations = append(row.Citations, cite)
	}
	row.Cards = append(row.Cards, o.Cards...)
	return row
}

// replayPlanSummary answers from a stored plan summary of the same run and manifest, with no provider call.
func (s *Service) replayPlanSummary(ctx context.Context, e wire.Envelope, manifest string, emit agent.Emit) bool {
	id, found, err := s.Store.FindPlanSummary(ctx, e.User.ID, e.Context.RunID, manifest)
	if err != nil || !found {
		return false
	}
	_, msgs, entries, err := s.Store.Get(ctx, e.User.ID, id)
	if err != nil {
		return false
	}
	var answer storedAssistant
	haveAnswer := false
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && json.Unmarshal(msgs[i].Content, &answer) == nil {
			haveAnswer = true
			break
		}
	}
	if !haveAnswer || answer.Text == "" || strings.HasPrefix(answer.Text, noAnswerPrefix) {
		return false
	}
	rd := redact.New(entries)
	send := func(name string, data any) { emit(wire.Event{Name: name, Data: data}) }
	send(wire.EventMeta, wire.Meta{RequestID: e.RequestID, ConversationID: id, Provider: e.Provider, Model: e.Model})
	if answer.Risk != nil {
		send(wire.EventRisk, wire.Risk{Level: answer.Risk.Level, Note: rd.Restore(answer.Risk.Note)})
	}
	send(wire.EventText, wire.Text{Delta: rd.Restore(answer.Text)})
	for _, cite := range answer.Citations {
		cite.Quote = rd.Restore(cite.Quote)
		send(wire.EventCite, cite)
	}
	for _, card := range answer.Cards {
		send(wire.EventCard, restoreCard(rd, card))
	}
	send(wire.EventUsage, wire.Usage{})
	send(wire.EventDone, wire.Done{Reason: wire.DoneComplete})
	return true
}

// readManifest reads the run once for the manifest id; any failure means "no memory for this turn".
func readManifest(ctx context.Context, api tools.APIClient, runID int64) string {
	var run struct {
		ManifestID string `json:"manifest_id"`
	}
	if err := api.Get(ctx, fmt.Sprintf("/api/v1/runs/%d", runID), nil, &run); err != nil {
		return ""
	}
	return run.ManifestID
}

// pageLabels is the label of the environment the page is about, or nothing when the page names none.
func pageLabels(ctx context.Context, labels tools.LabelLookup, page wire.PageContext) []string {
	var label string
	var err error
	switch {
	case page.RunID != 0:
		label, err = labels.LabelOfRun(ctx, page.RunID)
	case page.Environment != "":
		label, err = labels.LabelOf(ctx, page.Environment)
	default:
		return nil
	}
	if err != nil {
		label = tools.UnknownLabel
	}
	return []string{label}
}

// withoutDisabled removes the tools an administrator turned off from the plan and returns those the task would
// have had. whoami is never removed: every answer depends on it.
func withoutDisabled(plan agent.TaskPlan, disabled []string) (agent.TaskPlan, []string) {
	var kept, removed []string
	for _, name := range plan.Tools {
		if name != "whoami" && slices.Contains(disabled, name) {
			removed = append(removed, name)
			continue
		}
		kept = append(kept, name)
	}
	plan.Tools = kept
	return plan, removed
}

// turnedOffLine tells the model which tools are off, so it does not ask for them. The system prompts are static
// (they are cached), so the line goes into the message, like the page context.
func turnedOffLine(removed []string) string {
	if len(removed) == 0 {
		return ""
	}
	return "[Turned off by an administrator: " + strings.Join(removed, ", ") + "]\n\n"
}

// pageLine tells the model where the person is; empty when the page says nothing.
func pageLine(page wire.PageContext) string {
	var parts []string
	if page.Page != "" {
		parts = append(parts, "page "+page.Page)
	}
	if page.RunID != 0 {
		parts = append(parts, fmt.Sprintf("run_id %d", page.RunID))
	}
	if page.JobID != 0 {
		parts = append(parts, fmt.Sprintf("job_id %d", page.JobID))
	}
	if page.Environment != "" {
		parts = append(parts, "environment "+page.Environment)
	}
	if page.Service != "" {
		parts = append(parts, "service "+page.Service)
	}
	if len(parts) == 0 {
		return ""
	}
	return "[Page context: " + strings.Join(parts, ", ") + "]\n\n"
}

// contextJSON is the page context as stored with the conversation, plus the manifest id of a plan summary.
func contextJSON(page wire.PageContext, manifest string) json.RawMessage {
	raw, _ := json.Marshal(page)
	if manifest == "" {
		return raw
	}
	var fields map[string]any
	_ = json.Unmarshal(raw, &fields)
	fields["manifest_id"] = manifest
	raw, _ = json.Marshal(fields)
	return raw
}

func titleOf(message string) string {
	runes := []rune(strings.Join(strings.Fields(message), " "))
	if len(runes) > titleMaxRunes {
		runes = runes[:titleMaxRunes]
	}
	return string(runes)
}

func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("random source failed: " + err.Error())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// failTurn ends a stream that cannot start: one error event, then done.
func failTurn(emit agent.Emit, e wire.Envelope, code, message string) {
	emit(wire.Event{Name: wire.EventError, Data: wire.ErrorEvent{Code: code, Message: message, Provider: e.Provider}})
	emit(wire.Event{Name: wire.EventDone, Data: wire.Done{Reason: wire.DoneError}})
}

// ownerStream sends the loop's events to the owner with real names restored, and holds the loop's done back until
// the turn is stored.
type ownerStream struct {
	emit     agent.Emit
	rd       redact.Redactor
	restorer *Restorer
	done     string
}

func (o *ownerStream) send(name string, data any) { o.emit(wire.Event{Name: name, Data: data}) }

func (o *ownerStream) flush() {
	if rest := o.restorer.Flush(); rest != "" {
		o.send(wire.EventText, wire.Text{Delta: rest})
	}
}

func (o *ownerStream) forward(ev wire.Event) {
	switch data := ev.Data.(type) {
	case wire.Text:
		if delta := o.restorer.Push(data.Delta); delta != "" {
			o.send(wire.EventText, wire.Text{Delta: delta})
		}
		return
	case wire.Done:
		o.done = data.Reason
		return
	case wire.ToolLine:
		data.Args = o.rd.Restore(data.Args)
		ev.Data = data
	case wire.Cite:
		data.Quote = o.rd.Restore(data.Quote)
		ev.Data = data
	case wire.Card:
		ev.Data = restoreCard(o.rd, data)
	case wire.Risk:
		data.Note = o.rd.Restore(data.Note)
		ev.Data = data
	case wire.ErrorEvent:
		o.flush()
	}
	o.emit(ev)
}

// finish sends what is held back and then done; reason is the outcome's, which is the loop's own.
func (o *ownerStream) finish(reason string) {
	o.flush()
	if reason == "" {
		reason = o.done
	}
	if reason == "" {
		reason = wire.DoneError
	}
	o.send(wire.EventDone, wire.Done{Reason: reason})
}

func restoreCard(rd redact.Redactor, card wire.Card) wire.Card {
	card.Reason = rd.Restore(card.Reason)
	if card.Params != nil {
		params := make(map[string]any, len(card.Params))
		for k, v := range card.Params {
			params[k] = restoreValue(rd, v)
		}
		card.Params = params
	}
	return card
}

func restoreValue(rd redact.Redactor, v any) any {
	switch t := v.(type) {
	case string:
		return rd.Restore(t)
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = restoreValue(rd, item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[k] = restoreValue(rd, item)
		}
		return out
	}
	return v
}
