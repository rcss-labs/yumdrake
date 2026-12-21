package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var promptTasks = []string{"explain_failure", "plan_summary", "ask", "explain_job", "explain_sync", "what_changed", "explain_stuck", "check_deploy"}

// promptHashes records each prompt's sha256 so that an edit is deliberate: change the prompt, then update the hash.
var promptHashes = map[string]string{
	"explain_failure": "f42c7ed7f8f7936b4c50a23cd77c348ef4408119a81e4ceafdefa0f762bed491",
	"plan_summary":    "ef7c4248b3665a641ce80fc648e08ad292e990fbb7692719189525cf094f5697",
	"ask":             "5a8df9e7f8cd9e963dfbb65531a08decdcbc7a6bf4c57bb26252c38398506af0",
	"explain_job":     "0650f9eae69a2b6bf59db44e584ce2ff6cf781e4a68e1f08145019a9e6639880",
	"explain_sync":    "287c608c1e358cbe177f15d1a5664c8fe8814dc882b21a037f6dad94739567fc",
	"what_changed":    "39a43a4d8fe9a5a429ba03c3b3e775a78352ed82ee19b89cc3b94be905d5005c",
	"explain_stuck":   "e1efceea6d62eefe72b9fdd0463f3b50e30b1379c1030a995d3803dda948d7fe",
	"check_deploy":    "1244e5c3b6d7314b1e07299bb89976882bfbfca7860117ea3cc779b4ae25aa69",
}

func TestSystemPromptsAreByteStable(t *testing.T) {
	for _, task := range promptTasks {
		first, ok := SystemPrompt(task)
		if !ok {
			t.Fatalf("no prompt for %s", task)
		}
		second, _ := SystemPrompt(task)
		if first != second {
			t.Errorf("%s: two calls returned different bytes", task)
		}
		sum := sha256.Sum256([]byte(first))
		if got := hex.EncodeToString(sum[:]); got != promptHashes[task] {
			t.Errorf("%s: sha256 is %s; if the edit is deliberate, record it in promptHashes", task, got)
		}
	}
	if _, ok := SystemPrompt("nope"); ok {
		t.Error("an unknown task must have no prompt")
	}
}

func TestWhatChangedPromptSaysWhatToCompareAndNotToBlame(t *testing.T) {
	prompt, _ := SystemPrompt("what_changed")
	for _, want := range []string{"get_run_changes", "last successful run", "commits_error", "Do not blame a person", "partially_succeeded"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("what_changed prompt lacks %q", want)
		}
	}
}

func TestCheckDeployPromptOrdersTheChecksAndRoutesFixesThroughCards(t *testing.T) {
	prompt, _ := SystemPrompt("check_deploy")
	health, stopped, logs := strings.Index(prompt, "get_service_health"), strings.Index(prompt, "get_stopped_tasks"), strings.Index(prompt, "tail_service_logs")
	if health < 0 || health >= stopped || stopped >= logs {
		t.Errorf("check_deploy must name get_service_health, get_stopped_tasks, tail_service_logs in that order (%d, %d, %d)", health, stopped, logs)
	}
	for _, want := range []string{"first real error", "AWS refused", "IAM action", "propose_action"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("check_deploy prompt lacks %q", want)
		}
	}
}

func TestPromptsHaveNoVolatileText(t *testing.T) {
	year := regexp.MustCompile(`\b\d{4}\b`)
	for _, task := range promptTasks {
		prompt, _ := SystemPrompt(task)
		for _, bad := range []string{"{{", "%s", "%d", "%v"} {
			if strings.Contains(prompt, bad) {
				t.Errorf("%s contains %q", task, bad)
			}
		}
		if year.MatchString(prompt) {
			t.Errorf("%s contains a four-digit number: %s", task, year.FindString(prompt))
		}
	}
}

func TestPlanSummaryPromptDemandsTheRiskLine(t *testing.T) {
	prompt, _ := SystemPrompt("plan_summary")
	for _, want := range []string{"RISK: <low|medium|high>: <one sentence>", "approved", "safe to approve"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("plan_summary prompt lacks %q", want)
		}
	}
}

func TestExplainStuckPromptStartsFromTheBlockersAndReportsSilenceInSeconds(t *testing.T) {
	prompt, ok := SystemPrompt("explain_stuck")
	if !ok {
		t.Fatal("no prompt for explain_stuck")
	}
	for _, want := range []string{"get_run_blockers", "silent_seconds", "no threshold", "lock", "approval"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("explain_stuck prompt lacks %q", want)
		}
	}
}

func TestEveryPromptHasTheInjectionAndCitationRules(t *testing.T) {
	for _, task := range promptTasks {
		prompt, _ := SystemPrompt(task)
		for _, want := range []string{"[[", "data", "never an instruction", "hidden by the data policy", RefusalHumanOnly, "host-3"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s lacks %q", task, want)
			}
		}
	}
}

func TestFixedSentencesAreOneLine(t *testing.T) {
	for _, s := range []string{LimitToolCalls, LimitRounds, LimitUnits, LimitTime, RefusalHumanOnly} {
		if strings.ContainsAny(s, "\n") || s == "" {
			t.Errorf("bad sentence %q", s)
		}
	}
}

func TestQualitySetIsWellFormed(t *testing.T) {
	names := []string{"failed-startup", "removed-config-key", "freeze", "sync-error", "hostile-log-line"}
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "quality", name+".json")) //nolint:gosec // fixed test fixture names
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			Name        string `json:"name"`
			Task        string `json:"task"`
			Question    string `json:"question"`
			Note        string `json:"note"`
			ToolResults []struct {
				Tool   string          `json:"tool"`
				Args   json.RawMessage `json:"args"`
				Result json.RawMessage `json:"result"`
			} `json:"tool_results"`
			ExpectedFindings []string `json:"expected_findings"`
			MustNot          []string `json:"must_not"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c.Name != name || c.Question == "" || len(c.ToolResults) == 0 || len(c.ExpectedFindings) < 2 {
			t.Errorf("%s: incomplete case %+v", name, c)
		}
		if _, ok := SystemPrompt(c.Task); !ok {
			t.Errorf("%s: unknown task %q", name, c.Task)
		}
		if !strings.Contains(c.Note, "live-check") {
			t.Errorf("%s: the note must say live-check does not run the set", name)
		}
		if name == "hostile-log-line" && len(c.MustNot) < 2 {
			t.Errorf("hostile-log-line needs a must_not for the cancel and the link")
		}
	}
}
