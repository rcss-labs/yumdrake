package notify

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

const runLink = "https://yum.example.com/runs/42"

// rendered is a Message turned back into plain JSON, as Slack receives it.
type rendered struct {
	Text        string `json:"text"`
	Attachments []struct {
		Color  string           `json:"color"`
		Blocks []map[string]any `json:"blocks"`
	} `json:"attachments"`
}

func render(t *testing.T, e Event) (rendered, string) {
	t.Helper()
	raw, err := json.Marshal(Compose(e, "https://yum.example.com/"))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out rendered
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(out.Attachments) != 1 {
		t.Fatalf("attachments = %d, want 1", len(out.Attachments))
	}
	return out, string(raw)
}

// texts returns every mrkdwn or plain_text string in the blocks, in order.
func texts(blocks []map[string]any) []string {
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if s, ok := x["text"].(string); ok {
				out = append(out, s)
			}
			for k, child := range x {
				if k != "text" || isObject(child) {
					walk(child)
				}
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	for _, b := range blocks {
		walk(b)
	}
	return out
}

func isObject(v any) bool { _, ok := v.(map[string]any); return ok }

func contains(all []string, want string) bool {
	for _, s := range all {
		if strings.Contains(s, want) {
			return true
		}
	}
	return false
}

// button returns the first button's text and url.
func button(blocks []map[string]any) (text, url, style string) {
	for _, b := range blocks {
		if b["type"] != "actions" {
			continue
		}
		el := b["elements"].([]any)[0].(map[string]any)
		s, _ := el["style"].(string)
		return el["text"].(map[string]any)["text"].(string), el["url"].(string), s
	}
	return "", "", ""
}

func richEvent(kind, state string) Event {
	e := baseEvent(kind, state)
	e.Run.AWSAccount = "688227187804"
	e.Groups = []GroupVersion{{Label: "Backend services", Version: "2.31.0", Count: 4}, {Label: "Microservices", Version: "1.4.2", Count: 20}}
	return e
}

func TestComposeSucceeded(t *testing.T) {
	e := richEvent(KindFinished, "succeeded")
	e.Updated, e.Total = 24, 24
	started := time.Date(2026, 12, 2, 7, 45, 0, 0, time.UTC)
	finished := started.Add(9*time.Minute + 12*time.Second)
	e.Run.StartedAt, e.Run.FinishedAt = &started, &finished

	m, _ := render(t, e)
	if m.Attachments[0].Color != colorOK {
		t.Errorf("color = %q, want green", m.Attachments[0].Color)
	}
	all := texts(m.Attachments[0].Blocks)
	for _, want := range []string{"✅ Succeeded", "<" + runLink + "|Deploy backend>", "→ prod", "*Services updated*\n24 of 24", "*Took*\n9m 12s", "*Started by*\nalice", "Run #42", "prod (blue)", "account 688227187804"} {
		if !contains(all, want) {
			t.Errorf("blocks lack %q:\n%s", want, strings.Join(all, "\n---\n"))
		}
	}
	if text, url, _ := button(m.Attachments[0].Blocks); text != "Open run" || url != runLink {
		t.Errorf("button = %q %q, want Open run to the run", text, url)
	}
	if m.Text != Text(e, "https://yum.example.com/") {
		t.Errorf("fallback text = %q, want the plain Text()", m.Text)
	}
}

func TestComposeFailureListsServicesAndPointsAtThem(t *testing.T) {
	e := richEvent(KindFinished, "partially_succeeded")
	e.Updated, e.Total = 22, 24
	e.Failures = []Failure{{Service: "api", Step: "roll", Short: "the new tasks did not become healthy"}, {Service: "worker", Step: "verify"}}

	m, _ := render(t, e)
	if m.Attachments[0].Color != colorBad {
		t.Errorf("color = %q, want red", m.Attachments[0].Color)
	}
	all := texts(m.Attachments[0].Blocks)
	for _, want := range []string{"❌ Partly succeeded", "*Services updated*\n22 of 24", "✖ *api* in `roll`: the new tasks did not become healthy", "✖ *worker* in `verify`"} {
		if !contains(all, want) {
			t.Errorf("blocks lack %q:\n%s", want, strings.Join(all, "\n---\n"))
		}
	}
	if text, _, style := button(m.Attachments[0].Blocks); text != "See what failed" || style != "primary" {
		t.Errorf("button = %q (%q), want a primary See what failed", text, style)
	}
}

func TestComposeListsAtMostTenFailures(t *testing.T) {
	e := richEvent(KindFinished, "failed")
	for _, s := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		e.Failures = append(e.Failures, Failure{Service: "svc-" + s, Step: "roll"})
	}
	m, _ := render(t, e)
	all := texts(m.Attachments[0].Blocks)
	if !contains(all, "svc-j") || contains(all, "svc-k") || !contains(all, "and 2 more") {
		t.Errorf("want ten failures then \"and 2 more\":\n%s", strings.Join(all, "\n---\n"))
	}
}

func TestComposeApprovalRequested(t *testing.T) {
	e := richEvent(KindApprovalRequested, "waiting_approval")
	e.ApprovalExpires = 24 * time.Hour
	m, _ := render(t, e)
	if m.Attachments[0].Color != colorWait {
		t.Errorf("color = %q, want amber", m.Attachments[0].Color)
	}
	all := texts(m.Attachments[0].Blocks)
	for _, want := range []string{"⏳ Approval needed", "*Requested by*\nalice", "*Backend services*\n`2.31.0` · 4 services", "*Microservices*\n`1.4.2` · 20 services", "expires in 24h"} {
		if !contains(all, want) {
			t.Errorf("blocks lack %q:\n%s", want, strings.Join(all, "\n---\n"))
		}
	}
	if text, url, style := button(m.Attachments[0].Blocks); text != "Review and approve" || url != runLink || style != "primary" {
		t.Errorf("button = %q %q %q", text, url, style)
	}
}

func TestComposeColoursEveryKind(t *testing.T) {
	approved := richEvent(KindApproved, "")
	approved.Actor = "bob"
	rejected := richEvent(KindRejected, "")
	rejected.Actor = "bob"
	for _, tc := range []struct {
		e            Event
		color, title string
	}{
		{richEvent(KindStarted, "running"), colorRun, "🚀 Started"},
		{approved, colorOK, "👍 Approved by bob"},
		{rejected, colorBad, "🚫 Rejected by bob"},
		{richEvent(KindApprovalExpired, ""), colorMute, "⌛ Approval expired"},
		{richEvent(KindFinished, "cancelled"), colorMute, "⏹ Cancelled"},
		{richEvent(KindFinished, "needs_reconciliation"), colorBad, "⚠️ Needs reconciliation"},
	} {
		m, _ := render(t, tc.e)
		if m.Attachments[0].Color != tc.color || !contains(texts(m.Attachments[0].Blocks), tc.title) {
			t.Errorf("%s/%s: color %q, blocks %v; want %q and %q", tc.e.Kind, tc.e.Run.State, m.Attachments[0].Color, texts(m.Attachments[0].Blocks), tc.color, tc.title)
		}
	}
}

func TestComposeEscapesSlackMarkupInValues(t *testing.T) {
	e := richEvent(KindFinished, "failed")
	e.JobTitle = "Deploy <!channel> & friends"
	e.Requester = "<@U123>"
	e.Run.Environment = "prod<eu>"
	e.Groups = []GroupVersion{{Label: "<!here>", Version: "1.0", Count: 1}}
	e.Failures = []Failure{{Service: "api<1>", Step: "deploy", Short: "<!channel> & boom"}}
	for _, kind := range []string{KindApprovalRequested, KindApproved, KindRejected, KindStarted, KindFinished} {
		e.Kind = kind
		_, raw := render(t, e)
		// JSON escapes < and >, so look at the decoded strings.
		var decoded any
		_ = json.Unmarshal([]byte(raw), &decoded)
		flat, _ := json.Marshal(decoded)
		s := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&").Replace(string(flat))
		for _, bad := range []string{"<!channel>", "<@U123>", "<!here>", "<eu>", "<1>"} {
			if strings.Contains(s, bad) {
				t.Errorf("%s message contains raw %q", kind, bad)
			}
		}
	}
}

func TestDurationWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		45 * time.Second:                          "45s",
		9*time.Minute + 12*time.Second:            "9m 12s",
		time.Hour + 3*time.Minute + 9*time.Second: "1h 3m",
		0: "0s",
	} {
		if got := durationWords(d); got != want {
			t.Errorf("durationWords(%s) = %q, want %q", d, got, want)
		}
	}
}

func TestApprovalRequestListsTheRunsInputs(t *testing.T) {
	e := richEvent(KindApprovalRequested, "waiting_approval")
	e.Inputs = []InputValue{{Name: "Number of workers", Value: "8"}, {Name: "Why", Value: "<!channel> & peak"}}

	m, _ := render(t, e)
	all := strings.Join(texts(m.Attachments[0].Blocks), "\n---\n")
	for _, want := range []string{"*Inputs*", "Number of workers: 8", "Why: &lt;!channel&gt; &amp; peak"} {
		if !strings.Contains(all, want) {
			t.Errorf("card lacks %q:\n%s", want, all)
		}
	}
	text := Text(e, "https://y.example")
	for _, want := range []string{"Number of workers: 8", "Why: &lt;!channel&gt; &amp; peak"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	// Other messages, and a run without inputs, stay as they were.
	e.Inputs = nil
	m, _ = render(t, e)
	if strings.Contains(strings.Join(texts(m.Attachments[0].Blocks), "\n"), "*Inputs*") {
		t.Error("a run without inputs shows an Inputs field")
	}
}

func TestTheInputsFieldIsCappedSoSlackKeepsTheMessage(t *testing.T) {
	e := richEvent(KindApprovalRequested, "waiting_approval")
	for i := 0; i < 20; i++ {
		e.Inputs = append(e.Inputs, InputValue{Name: fmt.Sprintf("Input %d", i), Value: strings.Repeat("&<", 100)})
	}
	m, _ := render(t, e)
	var inputs string
	for _, text := range texts(m.Attachments[0].Blocks) {
		if strings.HasPrefix(text, "*Inputs*\n") {
			inputs = text
		}
	}
	if inputs == "" {
		t.Fatal("no Inputs field")
	}
	if n := len([]rune(inputs)); n > 1950 {
		t.Errorf("Inputs field is %d characters, want at most about 1900 (plus its heading)", n)
	}
	if !strings.HasSuffix(inputs, "…") {
		t.Errorf("a capped field should end with an ellipsis, ends %q", inputs[len(inputs)-10:])
	}
	if tail := regexp.MustCompile(`&[a-z]*$`).FindString(strings.TrimSuffix(inputs, "…")); tail != "" {
		t.Errorf("the cap cut an escape in half: the text ends with %q before the ellipsis", tail)
	}
}
