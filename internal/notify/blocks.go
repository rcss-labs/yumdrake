package notify

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Colours of the attachment edge, one per outcome (Slack's own palette).
const (
	colorWait = "#ecb22e" // waiting for approval
	colorRun  = "#36c5f0" // started
	colorOK   = "#2eb67d" // approved, succeeded
	colorBad  = "#e01e5a" // rejected, failed, partly succeeded, needs reconciliation
	colorMute = "#9a9a9e" // cancelled, expired
)

// maxFields is how many label/value fields one section may hold in Slack.
const maxFields = 10

// GroupVersion is one group a run deploys: its label, version (” for a group
// that needs none) and how many services it selects.
type GroupVersion struct {
	Label, Version string
	Count          int
}

// Message is a chat.postMessage body without the channel: Text is the plain
// summary Slack shows in notifications and where blocks cannot be shown,
// Attachments carry the coloured card.
type Message struct {
	Text        string       `json:"text"`
	Attachments []Attachment `json:"attachments,omitempty"`
}

// Attachment is a legacy attachment used only for its coloured edge; its
// content is Block Kit blocks.
type Attachment struct {
	Color  string  `json:"color"`
	Blocks []Block `json:"blocks"`
}

// Block is one Block Kit block, kept as a map so each block carries only the
// keys its type uses.
type Block map[string]any

func mrkdwn(s string) map[string]string { return map[string]string{"type": "mrkdwn", "text": s} }

func field(label, value string) map[string]string { return mrkdwn("*" + label + "*\n" + value) }

// Compose returns the Slack message for e: a card with the outcome, the facts
// as fields, any failures, a button to the run and a context line. Every value
// from a run, a job or a person is escaped for Slack, as in Text.
func Compose(e Event, publicURL string) Message {
	link := fmt.Sprintf("%s/runs/%d", strings.TrimRight(publicURL, "/"), e.Run.ID)
	r := e.Run
	env, label := slackEscape(r.Environment), slackEscape(r.Label)
	job := slackEscape(e.JobTitle)
	requester, actor := slackEscape(e.Requester), slackEscape(e.Actor)

	color, headline := colorMute, ""
	var fields []map[string]string
	var extra []Block
	buttonText, buttonPrimary := "Open run", false
	context := []string{fmt.Sprintf("Run #%d", r.ID), fmt.Sprintf("%s (%s)", env, label)}
	if r.AWSAccount != "" {
		context = append(context, "account "+slackEscape(r.AWSAccount))
	}

	switch e.Kind {
	case KindApprovalRequested:
		color, headline = colorWait, "⏳ Approval needed"
		fields = append(fields, field("Requested by", requester), field("Environment", fmt.Sprintf("%s (%s)", env, label)))
		fields = append(fields, groupFields(e.Groups)...)
		if len(e.Inputs) > 0 {
			fields = append(fields, field("Inputs", capLines(inputLines(e.Inputs), maxInputsFieldRunes)))
		}
		buttonText, buttonPrimary = "Review and approve", true
		if e.ApprovalExpires > 0 {
			context = append(context, "expires in "+durationWords(e.ApprovalExpires))
		}
	case KindApproved:
		color, headline = colorOK, "👍 Approved by "+actor
		fields = append(fields, field("Requested by", requester))
		fields = append(fields, groupFields(e.Groups)...)
	case KindRejected:
		color, headline = colorBad, "🚫 Rejected by "+actor
		fields = append(fields, field("Requested by", requester))
	case KindApprovalExpired:
		color, headline = colorMute, "⌛ Approval expired"
		fields = append(fields, field("Requested by", requester))
	case KindStarted:
		color, headline = colorRun, "🚀 Started"
		fields = append(fields, field("Started by", requester), field("Services", servicesWords(e.Groups)))
		fields = append(fields, groupFields(e.Groups)...)
		buttonText = "Watch the run"
	case KindFinished, KindFinishedFinal:
		color, headline = finishedLook(r.State)
		if r.State == "succeeded" && len(e.Allowed) > 0 {
			color, headline = colorWait, "⚠️ Succeeded with warnings"
		}
		fields = append(fields, field("Services updated", fmt.Sprintf("%d of %d", e.Updated, e.Total)))
		if r.StartedAt != nil && r.FinishedAt != nil {
			fields = append(fields, field("Took", durationWords(r.FinishedAt.Sub(*r.StartedAt))))
		}
		fields = append(fields, field("Started by", requester))
		fields = append(fields, groupFields(e.Groups)...)
		if len(e.Failures) > 0 {
			extra = append(extra, Block{"type": "section", "text": mrkdwn(failureList(e.Failures))})
			buttonText, buttonPrimary = "See what failed", true
		}
		if len(e.AlsoFailed) > 0 {
			extra = append(extra, Block{"type": "section", "text": mrkdwn(alsoFailedLine(e.AlsoFailed, e.FailedAfterwards))})
		}
		if strings.Contains(r.EndReason, AlwaysDidNotRunNote) {
			extra = append(extra, Block{"type": "section", "text": mrkdwn(AlwaysDidNotRunNote)})
		}
		if len(e.Allowed) > 0 {
			extra = append(extra, Block{"type": "section", "text": mrkdwn(allowedLine(e.Allowed))})
		}
		if e.RestoreNote != "" {
			extra = append(extra, Block{"type": "section", "text": mrkdwn(slackEscape(e.RestoreNote))})
		}
		if len(e.ChildRuns) > 0 {
			extra = append(extra, Block{"type": "section", "text": mrkdwn(slackEscape(childRunsLine(e.ChildRuns)))})
		}
		if e.RestoreRunID != 0 {
			extra = append(extra, Block{"type": "section", "text": mrkdwn(restoreStartedLine(e.RestoreRunID))})
		}
	default:
		headline = slackEscape(e.Kind)
	}

	blocks := []Block{{"type": "section", "text": mrkdwn(fmt.Sprintf("*%s · <%s|%s> → %s*", headline, link, job, env))}}
	if len(fields) > maxFields {
		fields = fields[:maxFields]
	}
	if len(fields) > 0 {
		blocks = append(blocks, Block{"type": "section", "fields": fields})
	}
	blocks = append(blocks, extra...)
	btn := map[string]any{"type": "button", "text": map[string]any{"type": "plain_text", "text": buttonText, "emoji": true}, "url": link}
	if buttonPrimary {
		btn["style"] = "primary"
	}
	blocks = append(blocks,
		Block{"type": "actions", "elements": []any{btn}},
		Block{"type": "context", "elements": []any{mrkdwn(strings.Join(context, "  ·  "))}},
	)
	return Message{Text: Text(e, publicURL), Attachments: []Attachment{{Color: color, Blocks: blocks}}}
}

func finishedLook(state string) (color, headline string) {
	switch state {
	case "succeeded":
		return colorOK, "✅ Succeeded"
	case "partially_succeeded":
		return colorBad, "❌ Partly succeeded"
	case "failed":
		return colorBad, "❌ Failed"
	case "cancelled":
		return colorMute, "⏹ Cancelled"
	case "needs_reconciliation":
		return colorBad, "⚠️ Needs reconciliation"
	}
	return colorMute, "Ended (" + slackEscape(state) + ")"
}

// groupFields gives one field per group: its label, its version and how many services.
func groupFields(groups []GroupVersion) []map[string]string {
	out := make([]map[string]string, 0, len(groups))
	for _, g := range groups {
		value := plural(g.Count, "service")
		if g.Version != "" {
			value = "`" + slackEscape(g.Version) + "` · " + value
		}
		out = append(out, field(slackEscape(g.Label), value))
	}
	return out
}

func servicesWords(groups []GroupVersion) string {
	total := 0
	for _, g := range groups {
		total += g.Count
	}
	return fmt.Sprintf("%s in %s", plural(total, "service"), plural(len(groups), "group"))
}

func failureList(failures []Failure) string {
	listed := failures
	if len(listed) > maxListedFailures {
		listed = listed[:maxListedFailures]
	}
	lines := make([]string, 0, len(listed)+1)
	for _, f := range listed {
		line := "✖ *" + slackEscape(f.Service) + "*"
		if f.Step != "" {
			line += " in `" + slackEscape(f.Step) + "`"
		}
		if f.Short != "" {
			line += ": " + slackEscape(truncateRunes(f.Short, maxShortRunes))
		}
		lines = append(lines, line)
	}
	if more := len(failures) - len(listed); more > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", more))
	}
	return strings.Join(lines, "\n")
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// durationWords writes d as "45s", "9m 12s" or "1h 3m".
func durationWords(d time.Duration) string {
	s := int(d.Round(time.Second).Seconds())
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	default:
		return fmt.Sprintf("%dh %dm", s/3600, (s%3600)/60)
	}
}

// maxInputsFieldRunes keeps the Inputs field well inside what Slack accepts for
// one field (3000 characters), whatever the job asks.
const maxInputsFieldRunes = 1900

var partialEntity = regexp.MustCompile(`&[a-z]*$`)

// capLines joins already escaped lines with newlines, at most limit characters,
// ending with "…" when lines had to be left out. It never cuts an escape such as
// &amp; in half.
func capLines(lines []string, limit int) string {
	var out strings.Builder
	used := 0
	for _, line := range lines {
		n := len([]rune(line))
		if used > 0 {
			n++
		}
		if used+n > limit-1 { // one character is kept for the ellipsis
			room := limit - 1 - used
			if used > 0 {
				room--
			}
			if used == 0 || room > 20 {
				if used > 0 {
					out.WriteString("\n")
				}
				cut := string([]rune(line)[:max(room, 0)])
				out.WriteString(partialEntity.ReplaceAllString(cut, ""))
			}
			out.WriteString("…")
			return out.String()
		}
		if used > 0 {
			out.WriteString("\n")
		}
		out.WriteString(line)
		used += n
	}
	return out.String()
}
