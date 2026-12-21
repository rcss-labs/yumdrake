package api

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
)

func TestExplainStuckNeedsARunAndUsesTheFastSlot(t *testing.T) {
	req := assistantChatRequest{Task: assistantproxy.TaskExplainStuck, Message: "why is it waiting?"}
	req.Context.Page = "run"
	if got := req.problem(); got != "context.run_id is required for this task" {
		t.Errorf("without a run: problem = %q", got)
	}
	req.Context.RunID = 7
	if got := req.problem(); got != "" {
		t.Errorf("with a run: problem = %q, want none", got)
	}
	if slot, ok := assistantproxy.SlotFor(assistantproxy.TaskExplainStuck); !ok || slot != assistantproxy.SlotFast {
		t.Errorf("SlotFor(explain_stuck) = %q, %v; want fast", slot, ok)
	}
}
