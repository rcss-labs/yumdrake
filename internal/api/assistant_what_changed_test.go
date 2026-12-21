package api

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
)

func TestWhatChangedIsADeepTaskThatNeedsARun(t *testing.T) {
	if slot, ok := assistantproxy.SlotFor(assistantproxy.TaskWhatChanged); !ok || slot != assistantproxy.SlotDeep {
		t.Fatalf("SlotFor(what_changed) = %q, %v; want the deep slot", slot, ok)
	}
	req := assistantChatRequest{Task: assistantproxy.TaskWhatChanged, Message: "What changed?", Context: assistantproxy.PageContext{Page: "run"}}
	if req.problem() == "" {
		t.Error("what_changed without a run id was accepted")
	}
	req.Context.RunID = 7
	if got := req.problem(); got != "" {
		t.Errorf("what_changed with a run id: %q", got)
	}
}
