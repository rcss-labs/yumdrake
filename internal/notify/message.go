// Package notify words Slack messages for run events.
package notify

import (
	"fmt"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// Event kinds a message can be worded for.
const (
	KindApprovalRequested = "approval_requested"
	KindApproved          = "approved"
	KindRejected          = "rejected"
	KindApprovalExpired   = "approval_expired"
	KindStarted           = "started"
	KindFinished          = "finished"
	// KindFinishedFinal is the same message as KindFinished, sent once more when
	// a run that was announced as finished (it needed reconciliation) reaches its
	// final state after failure steps ran, a restore was made or refused.
	KindFinishedFinal = "finished_final"
)

// AlwaysDidNotRunNote ends the end reason of a run that a person cancelled while
// the steps of its outcome ran, when its always steps were left unrun; the
// finished message repeats it.
const AlwaysDidNotRunNote = "The always steps did not run: the run was cancelled."

const (
	maxListedFailures = 10
	maxShortRunes     = 200
)

// Event is everything needed to word one message.
type Event struct {
	Kind      string
	Run       store.Run
	JobTitle  string
	Versions  string // "Backend services 2.31.0 (4), Microservices 1.4.2 (20)"
	Requester string // who asked for the run
	Actor     string // who decided, for approved and rejected
	// Updated and Total count services, for finished.
	Updated, Total int
	// UpdatedServices names the updated services, sorted, for finished.
	UpdatedServices []string
	Failures        []Failure // for finished
	// AlsoFailed are the steps of the job's on_failure, on_success and always blocks that failed after
	// the run did (one per step and service); RestoreNote says why the automatic
	// restore was not made, "" when there is nothing to say. Both are for finished.
	AlsoFailed []Failure
	// Allowed are the legs of steps with allow_failure that failed without
	// failing the run (one per step and service), for finished.
	Allowed []Failure
	// FailedAfterwards is set when no service failed and the steps in AlsoFailed
	// (of on_success or always) are why the run ended failed: they are then
	// listed as "Failed afterwards", not as "Also failed afterwards".
	FailedAfterwards bool
	RestoreNote      string
	// RestoreRunID is the restore run the failed run started automatically; 0 for none.
	RestoreRunID int64
	// ChildRuns are the runs the job's run-job steps started, for finished.
	ChildRuns []ChildRun
	// Groups are what the run deploys, group by group, for the card's fields.
	Groups []GroupVersion
	// ApprovalExpires is how long an approver has, for approval_requested.
	ApprovalExpires time.Duration
	// Inputs are the answers the run was planned with, for approval_requested.
	Inputs []InputValue
}

// InputValue is one answer to a job's input, as the approval request shows it:
// the input's title and the text that was filled in.
type InputValue struct{ Name, Value string }

// inputLines words each answer, escaped and cut short.
func inputLines(inputs []InputValue) []string {
	lines := make([]string, len(inputs))
	for i, input := range inputs {
		lines[i] = slackEscape(input.Name) + ": " + slackEscape(truncateRunes(input.Value, maxShortRunes))
	}
	return lines
}

// Failure is one failed service with a short reason (never a raw error body).
type Failure struct{ Service, Step, Short string }

// Text returns the message for e: its wording, a newline, then the run's link.
// Every value is escaped for Slack (&, < and >), so a job title cannot ping a
// channel or forge a link; only the run link is built here and left as is.
func Text(e Event, publicURL string) string {
	r := e.Run
	r.Environment, r.Label = slackEscape(r.Environment), slackEscape(r.Label)
	e.JobTitle, e.Requester = slackEscape(e.JobTitle), slackEscape(e.Requester)
	e.Actor, e.Versions = slackEscape(e.Actor), slackEscape(e.Versions)
	var body string
	switch e.Kind {
	case KindApprovalRequested:
		body = fmt.Sprintf("%s wants to run \"%s\" in %s (%s): %s. Review and approve:", e.Requester, e.JobTitle, r.Environment, r.Label, e.Versions)
		if len(e.Inputs) > 0 {
			body += "\nInputs: " + strings.Join(inputLines(e.Inputs), "; ")
		}
	case KindApproved:
		body = fmt.Sprintf("Approved by %s: \"%s\" in %s.", e.Actor, e.JobTitle, r.Environment)
	case KindRejected:
		body = fmt.Sprintf("Rejected by %s: \"%s\" in %s.", e.Actor, e.JobTitle, r.Environment)
	case KindApprovalExpired:
		body = fmt.Sprintf("The approval request for \"%s\" in %s expired.", e.JobTitle, r.Environment)
	case KindStarted:
		body = fmt.Sprintf("Started: \"%s\" in %s by %s.", e.JobTitle, r.Environment, e.Requester)
	case KindFinished, KindFinishedFinal:
		body = fmt.Sprintf("%s: \"%s\" in %s. %d of %d services updated.", outcomeOf(e), e.JobTitle, r.Environment, e.Updated, e.Total)
		if len(e.Failures) > 0 {
			body += "\n" + failureLine(e.Failures)
		}
		if len(e.AlsoFailed) > 0 {
			body += "\n" + alsoFailedLine(e.AlsoFailed, e.FailedAfterwards)
		}
		if strings.Contains(r.EndReason, AlwaysDidNotRunNote) {
			body += "\n" + AlwaysDidNotRunNote
		}
		if len(e.Allowed) > 0 {
			body += "\n" + allowedLine(e.Allowed)
		}
		if e.RestoreNote != "" {
			body += "\n" + slackEscape(e.RestoreNote)
		}
		if len(e.ChildRuns) > 0 {
			body += "\n" + slackEscape(childRunsLine(e.ChildRuns))
		}
		if e.RestoreRunID != 0 {
			body += "\n" + restoreStartedLine(e.RestoreRunID)
		}
	default:
		body = fmt.Sprintf("Run %d: %s", r.ID, e.Kind)
	}
	return fmt.Sprintf("%s\n%s/runs/%d", body, strings.TrimRight(publicURL, "/"), r.ID)
}

func restoreStartedLine(id int64) string {
	return fmt.Sprintf("Restore run #%d started automatically", id)
}

// outcomeOf is the word for the run's end: a success that had allowed failures
// says so.
func outcomeOf(e Event) string {
	if e.Run.State == "succeeded" && len(e.Allowed) > 0 {
		return "Succeeded with warnings"
	}
	return outcome(e.Run.State)
}

// allowedLine lists the legs that failed with allow_failure, and the step each
// belongs to.
func allowedLine(failures []Failure) string {
	listed := failures
	if len(listed) > maxListedFailures {
		listed = listed[:maxListedFailures]
	}
	parts := make([]string, 0, len(listed))
	for _, f := range listed {
		part := slackEscape(f.Step) + " failed for " + slackEscape(f.Service)
		if f.Short != "" {
			part += " (" + slackEscape(truncateRunes(f.Short, maxShortRunes)) + ")"
		}
		parts = append(parts, part)
	}
	line := "Allowed to fail: " + strings.Join(parts, ", ")
	if more := len(failures) - len(listed); more > 0 {
		line += fmt.Sprintf(", and %d more", more)
	}
	return line
}

func outcome(state string) string {
	switch state {
	case "succeeded":
		return "Succeeded"
	case "partially_succeeded":
		return "Partly succeeded"
	case "failed":
		return "Failed"
	case "cancelled":
		return "Cancelled"
	case "needs_reconciliation":
		return "Needs reconciliation"
	}
	return fmt.Sprintf("Ended (%s)", slackEscape(state))
}

func failureLine(failures []Failure) string {
	listed := failures
	if len(listed) > maxListedFailures {
		listed = listed[:maxListedFailures]
	}
	parts := make([]string, 0, len(listed))
	for _, f := range listed {
		if f.Short == "" {
			parts = append(parts, slackEscape(f.Service))
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", slackEscape(f.Service), slackEscape(truncateRunes(f.Short, maxShortRunes))))
	}
	line := "Failed: " + strings.Join(parts, ", ")
	if more := len(failures) - len(listed); more > 0 {
		line += fmt.Sprintf(", and %d more", more)
	}
	return line
}

// alsoFailedLine lists the steps after the run that failed, with the service each
// failed for. alone says nothing else failed: the run ended failed because of
// them.
func alsoFailedLine(failures []Failure, alone bool) string {
	listed := failures
	if len(listed) > maxListedFailures {
		listed = listed[:maxListedFailures]
	}
	parts := make([]string, 0, len(listed))
	for _, f := range listed {
		part := slackEscape(f.Step) + " for " + slackEscape(f.Service)
		if f.Short != "" {
			part += " (" + slackEscape(truncateRunes(f.Short, maxShortRunes)) + ")"
		}
		parts = append(parts, part)
	}
	prefix := "Also failed afterwards: "
	if alone {
		prefix = "Failed afterwards: "
	}
	line := prefix + strings.Join(parts, ", ")
	if more := len(failures) - len(listed); more > 0 {
		line += fmt.Sprintf(", and %d more", more)
	}
	return line
}

// slackEscape applies Slack's text rules: &, < and > are written as entities.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// EscapeSlack is slackEscape for other packages: the text a value from a job,
// an inventory or a person becomes before it is put in a Slack message.
func EscapeSlack(s string) string { return slackEscape(s) }

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ChildRun is a run a run-job step of the run started.
type ChildRun struct {
	Run    int64
	Job    string
	Result string // how it ended, as its state
}

// childRunsLine names the runs the run started, so a reader of the message can
// follow them: "Started runs: #12 deploy-frontends (succeeded), #13 ...".
func childRunsLine(runs []ChildRun) string {
	parts := make([]string, len(runs))
	for i, r := range runs {
		parts[i] = fmt.Sprintf("#%d %s (%s)", r.Run, r.Job, strings.ReplaceAll(r.Result, "_", " "))
	}
	return "Started runs: " + strings.Join(parts, ", ")
}
