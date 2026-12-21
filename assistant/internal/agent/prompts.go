package agent

import (
	"embed"
)

// The fixed sentences that end an answer when a limit is hit, and the refusal for the actions that stay with a person.
// They are constants so the loop, the prompts and the tests say the same words.
const (
	LimitToolCalls   = "I stopped here: one answer may use 12 tool calls."
	LimitRounds      = "I stopped here: one answer may take 8 rounds."
	LimitUnits       = "I stopped here: this answer reached your allowance."
	LimitTime        = "I stopped here: one answer may take 2 minutes."
	RefusalHumanOnly = "I can't do that. Approving, rejecting, restoring and freezing stay with a person: I only read, explain and propose a run, a re-run or a cancel for you to confirm."
)

//go:embed prompts/*.md
var promptFiles embed.FS

// SystemPrompt returns the system prompt of task. It is plain text with no date, user name or template variable, so
// its bytes never change between requests and the provider can cache it. It is false for an unknown task.
func SystemPrompt(task string) (string, bool) {
	switch task {
	case "explain_failure", "plan_summary", "ask", "explain_job", "explain_sync", "what_changed", "explain_stuck", "check_deploy":
	default:
		return "", false
	}
	raw, err := promptFiles.ReadFile("prompts/" + task + ".md")
	if err != nil {
		return "", false
	}
	return string(raw), true
}
