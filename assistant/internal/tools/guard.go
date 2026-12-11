package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	hiddenReason      = "data policy"
	unlabelledName    = "unlabelled environment"
	citeQuoteMaxChars = 200
)

// LabelSet collects the labels whose data a turn let reach the provider.
type LabelSet struct {
	mu     sync.Mutex
	labels map[string]bool
}

// Add records labels; it is safe for concurrent use.
func (s *LabelSet) Add(labels ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.labels == nil {
		s.labels = map[string]bool{}
	}
	for _, label := range labels {
		s.labels[label] = true
	}
}

// Labels is the recorded labels, sorted.
func (s *LabelSet) Labels() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.labels))
	for label := range s.labels {
		out = append(out, label)
	}
	sort.Strings(out)
	return out
}

// Guard is the single place where the data policy and redaction are applied to what a provider may see.
type Guard struct {
	Policy   wire.Policy
	Provider string
	Redactor redact.Redactor
	// Seen, when set, records the label of every row and page context that passes to the provider.
	Seen *LabelSet
}

// Allows reports whether today's policy lets data of label go to the guard's provider.
func (g Guard) Allows(label string) bool { return g.allows(g.labelPolicy(label)) }

func (g Guard) see(labels ...string) {
	if g.Seen != nil {
		g.Seen.Add(labels...)
	}
}

func (g Guard) redactor() redact.Redactor {
	if g.Redactor == nil {
		return redact.New(nil)
	}
	return g.Redactor
}

// labelPolicy is the policy of a label; unknown and missing labels get the default, and a zero default reads as bedrock_only with redaction.
func (g Guard) labelPolicy(label string) wire.LabelPolicy {
	if label != UnknownLabel {
		if p, ok := g.Policy.Labels[label]; ok {
			return p
		}
	}
	if g.Policy.Default == (wire.LabelPolicy{}) {
		return wire.LabelPolicy{Send: "bedrock_only", Redact: true}
	}
	return g.Policy.Default
}

func (g Guard) allows(p wire.LabelPolicy) bool {
	switch p.Send {
	case "any":
		return true
	case "bedrock_only":
		return g.Provider == "bedrock"
	default: // "none" and anything unrecognised
		return false
	}
}

// Apply drops the rows the policy forbids for the provider, says so in Hidden and Notes, then redacts or strips credentials.
func (g Guard) Apply(res Result) Result {
	out := Result{Hidden: append([]Hidden{}, res.Hidden...), Notes: nil}
	dropped := map[string]int{}
	redactAll := false
	for _, row := range res.Rows {
		if row.Label != "" {
			p := g.labelPolicy(row.Label)
			if !g.allows(p) {
				dropped[row.Label]++
				continue
			}
			redactAll = redactAll || p.Redact
			g.see(row.Label)
		}
		out.Rows = append(out.Rows, row)
	}
	if len(out.Rows) > 0 && !hasLabelled(out.Rows) {
		// Nothing labelled remains to say what the result needs, so the policy as a whole decides.
		redactAll = g.policyRedacts()
	}
	rd := g.redactor()
	text := rd.Credentials
	if redactAll {
		text = rd.Text
	}
	// Map keys are masked too: Redactor.Value leaves them alone, yet they can hold names (legs by host, for one).
	value := func(v any) any { return mapStrings(v, text) }
	for i, row := range out.Rows {
		out.Rows[i] = Row{Label: row.Label, Handles: row.Handles, Fields: normaliseFields(row.Fields, value)}
	}
	for _, note := range res.Notes {
		out.Notes = append(out.Notes, text(note))
	}
	for i, h := range out.Hidden {
		out.Hidden[i].Label = text(displayLabel(h.Label))
	}
	names := make([]string, 0, len(dropped))
	for label := range dropped {
		names = append(names, label)
	}
	sort.Strings(names)
	for _, label := range names {
		name := displayLabel(label)
		out.Hidden = append(out.Hidden, Hidden{Label: text(name), Count: dropped[label], Reason: hiddenReason})
		noun := "rows"
		if dropped[label] == 1 {
			noun = "row"
		}
		out.Notes = append(out.Notes, fmt.Sprintf("%d %s %s hidden: %s", dropped[label], text(name), noun, hiddenReason))
	}
	return out
}

func displayLabel(label string) string {
	if label == UnknownLabel || label == "" {
		return unlabelledName
	}
	return label
}

// Text guards free text (the page context, the person's message): redacted when any given label asks for it, else credentials only.
func (g Guard) Text(s string, labels ...string) string {
	rd := g.redactor()
	redacting := len(labels) == 0 && g.policyRedacts()
	for _, label := range labels {
		redacting = redacting || g.labelPolicy(label).Redact
	}
	if redacting {
		return rd.Text(s)
	}
	return rd.Credentials(s)
}

func (g Guard) policyRedacts() bool {
	redacting := g.Policy.Default.Redact || g.Policy.Default == (wire.LabelPolicy{})
	for _, p := range g.Policy.Labels {
		redacting = redacting || p.Redact
	}
	return redacting
}

func hasLabelled(rows []Row) bool {
	for _, row := range rows {
		if row.Label != "" {
			return true
		}
	}
	return false
}

// normaliseFields turns typed values into plain JSON values so every string is reachable, then maps them.
func normaliseFields(fields map[string]any, mapper func(any) any) map[string]any {
	raw, err := json.Marshal(fields)
	if err != nil {
		return map[string]any{"error": "result could not be serialised"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var plain map[string]any
	if err := dec.Decode(&plain); err != nil {
		return map[string]any{"error": "result could not be serialised"}
	}
	if plain == nil {
		plain = map[string]any{}
	}
	mapped, _ := mapper(plain).(map[string]any)
	return mapped
}

func mapStrings(v any, f func(string) string) any {
	switch t := v.(type) {
	case string:
		return f(t)
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = mapStrings(item, f)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[f(k)] = mapStrings(item, f)
		}
		return out
	default:
		return v
	}
}

// GuardedTool is the only tool type internal/agent accepts: its output has passed the Guard.
type GuardedTool struct {
	tool  Tool
	guard Guard
}

// Guarded wraps every tool of all so that none can answer without passing g.
func Guarded(all []Tool, g Guard) []GuardedTool {
	guarded := make([]GuardedTool, len(all))
	for i, tool := range all {
		guarded[i] = GuardedTool{tool: tool, guard: g}
	}
	return guarded
}

// Def is the wrapped tool's definition.
func (t GuardedTool) Def() provider.ToolDef { return t.tool.Def() }

// Run runs the tool, applies the guard and serialises the result; cites hold only rows that remain.
func (t GuardedTool) Run(ctx context.Context, args json.RawMessage) (string, map[string]wire.Cite, *wire.Card, Status) {
	res, status, err := t.tool.Run(ctx, args)
	if err != nil {
		res, status = Result{Notes: []string{"the tool failed"}}, StatusError
	}
	var proposal *wire.Card
	if card, ok := ProposalOf(res); ok {
		proposal = &card
	}
	guarded := t.guard.Apply(res)
	return serialiseResult(guarded), citesOf(guarded), proposal, status
}

func serialiseResult(res Result) string {
	rows := make([]map[string]any, len(res.Rows))
	for i, row := range res.Rows {
		m := make(map[string]any, len(row.Fields)+1)
		for k, v := range row.Fields {
			m[k] = v
		}
		handles := row.Handles
		if handles == nil {
			handles = []string{}
		}
		m["handles"] = handles
		rows[i] = m
	}
	hidden := make([]map[string]any, len(res.Hidden))
	for i, h := range res.Hidden {
		hidden[i] = map[string]any{"label": h.Label, "count": h.Count, "reason": h.Reason}
	}
	notes := res.Notes
	if notes == nil {
		notes = []string{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"rows": rows, "hidden": hidden, "notes": notes}); err != nil {
		return `{"rows":[],"hidden":[],"notes":["the result could not be serialised"]}`
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

func citesOf(res Result) map[string]wire.Cite {
	cites := map[string]wire.Cite{}
	for _, row := range res.Rows {
		for _, handle := range row.Handles {
			cite, ok := ParseHandle(handle)
			if !ok {
				continue
			}
			cite.Quote = Clip(quoteOf(cite.Kind, row.Fields), citeQuoteMaxChars)
			cites[handle] = cite
		}
	}
	return cites
}

func fieldText(fields map[string]any, key string) string {
	switch v := fields[key].(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

// quoteOf is the text a citation shows: a log line, a changed key, a doc snippet, or a one-line summary.
func quoteOf(kind string, fields map[string]any) string {
	switch kind {
	case "log":
		return fieldText(fields, "text")
	case "config":
		return strings.TrimSpace(fieldText(fields, "key") + " " + fieldText(fields, "change"))
	case "doc":
		if s := fieldText(fields, "snippet"); s != "" {
			return s
		}
		return fieldText(fields, "text")
	}
	order := map[string][]string{
		"run":   {"job", "environment", "state", "id", "wait_reason", "reason"},
		"audit": {"action", "actor", "target", "detail"},
		"job":   {"name", "title", "id"},
	}[kind]
	var parts []string
	for _, key := range order {
		if v := fieldText(fields, key); v != "" {
			parts = append(parts, key+"="+v)
		}
	}
	return strings.Join(parts, " ")
}
