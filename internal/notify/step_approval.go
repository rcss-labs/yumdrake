package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// KindStepApprovalPrefix starts the kind of a message about a mid-run
// approval: "step_approval:<approval id>:<event>", so each request has its
// own messages (a run has at most one notification per kind).
const KindStepApprovalPrefix = "step_approval:"

// Events of a mid-run approval message.
const (
	StepApprovalRequested = "requested"
	StepApprovalApproved  = "approved"
	StepApprovalRejected  = "rejected"
	StepApprovalExpired   = "expired"
)

// maxSummaryLines is how many lines of an approval's summary the request shows.
const maxSummaryLines = 10

// StepApprovalNotice is what a mid-run approval message says.
type StepApprovalNotice struct {
	Approval store.StepApproval
	// Event is one of the StepApproval* events.
	Event string
	// Job, Environment and RequestedBy (a display name) describe the run.
	Job, Environment, RequestedBy string
	// By is who decided, for approved and rejected; "" otherwise.
	By string
	// Channel is where the message goes: the job's approval.slack or
	// notify.slack, as for job approvals. "" or spec.ApprovalSlackNone sends nothing.
	Channel   string
	PublicURL string
}

// EnqueueStepApproval queues the Slack message of a mid-run approval event, in
// the caller's transaction. Queuing the same event twice does nothing.
func EnqueueStepApproval(ctx context.Context, tx store.DBTX, n StepApprovalNotice, now time.Time) error {
	if n.Channel == "" || n.Channel == spec.ApprovalSlackNone {
		return nil
	}
	text, err := stepApprovalText(n, n.PublicURL)
	if err != nil {
		return err
	}
	kind := fmt.Sprintf("%s%d:%s", KindStepApprovalPrefix, n.Approval.ID, n.Event)
	payload, err := json.Marshal(Message{Text: text})
	if err != nil {
		return fmt.Errorf("render notification: %w", err)
	}
	return store.EnqueueNotification(ctx, tx, store.Notification{
		RunID: n.Approval.RunID, Kind: kind, Channel: n.Channel, Payload: payload, NextAttemptAt: now, CreatedAt: now,
	})
}

// stepApprovalText is the message for n's event, ending in the run's link.
// Every value from a step or a person is escaped for Slack.
func stepApprovalText(n StepApprovalNotice, publicURL string) (string, error) {
	a := n.Approval
	job, environment := slackEscape(n.Job), slackEscape(n.Environment)
	title := slackEscape(a.Title)
	var lines []string
	switch n.Event {
	case StepApprovalRequested:
		lines = append(lines, fmt.Sprintf("Approval needed in run #%d (%s in %s, started by %s): %s",
			a.RunID, job, environment, slackEscape(n.RequestedBy), title))
		if approvers := approversLine(a); approvers != "" {
			lines = append(lines, approvers)
		}
		if a.Required > 1 {
			lines = append(lines, fmt.Sprintf("Needs %d approvals", a.Required))
		}
		if !a.ExpiresAt.IsZero() {
			lines = append(lines, "Expires "+a.ExpiresAt.UTC().Format("2006-01-02 15:04:05 UTC"))
		}
		lines = append(lines, summaryLines(a.Summary)...)
		if a.Link != "" {
			lines = append(lines, "Link: "+slackEscape(a.Link))
		}
	case StepApprovalApproved:
		lines = append(lines, fmt.Sprintf("Approved by %s in run #%d (%s in %s): %s",
			slackEscape(n.By), a.RunID, job, environment, title))
	case StepApprovalRejected:
		lines = append(lines, fmt.Sprintf("Rejected by %s in run #%d (%s in %s): %s",
			slackEscape(n.By), a.RunID, job, environment, title))
		if a.Comment != "" {
			lines = append(lines, "Comment: "+slackEscape(a.Comment))
		}
	case StepApprovalExpired:
		lines = append(lines, fmt.Sprintf("Nobody approved in time in run #%d (%s in %s): %s",
			a.RunID, job, environment, title))
	default:
		return "", fmt.Errorf("unknown step approval event %q", n.Event)
	}
	lines = append(lines, fmt.Sprintf("%s/runs/%d", strings.TrimRight(publicURL, "/"), a.RunID))
	return strings.Join(lines, "\n"), nil
}

// approversLine names who may approve, or "" when nobody is named.
func approversLine(a store.StepApproval) string {
	var parts []string
	if len(a.ApproverGroups) > 0 {
		parts = append(parts, "groups "+joinEscaped(a.ApproverGroups))
	}
	if len(a.ApproverUsers) > 0 {
		parts = append(parts, "people "+joinEscaped(a.ApproverUsers))
	}
	if len(parts) == 0 {
		return ""
	}
	return "Approvers: " + strings.Join(parts, "; ")
}

func joinEscaped(values []string) string {
	escaped := make([]string, len(values))
	for i, v := range values {
		escaped[i] = slackEscape(v)
	}
	return strings.Join(escaped, ", ")
}

// summaryLines returns the first maxSummaryLines lines of summary, escaped, and
// an ellipsis line when there were more.
func summaryLines(summary string) []string {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return nil
	}
	raw := strings.Split(summary, "\n")
	var lines []string
	for i, line := range raw {
		if i == maxSummaryLines {
			lines = append(lines, "…")
			break
		}
		lines = append(lines, slackEscape(strings.TrimRight(line, "\r")))
	}
	return lines
}
