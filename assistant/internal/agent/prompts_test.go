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

var promptTasks = []string{"explain_failure", "plan_summary", "ask", "explain_job", "explain_sync"}

// promptHashes records each prompt's sha256 so that an edit is deliberate: change the prompt, then update the hash.
var promptHashes = map[string]string{
	"explain_failure": "86b8dcba52f5e9bd0d2809211ef499d4775526d770bd4dee441c86d64b3828b8",
	"plan_summary":    "ef7c4248b3665a641ce80fc648e08ad292e990fbb7692719189525cf094f5697",
	"ask":             "e88ee5b90dda9d20a819e41ea2f4a7ce1426538c87304432430fb581e02ba30b",
	"explain_job":     "0650f9eae69a2b6bf59db44e584ce2ff6cf781e4a68e1f08145019a9e6639880",
	"explain_sync":    "287c608c1e358cbe177f15d1a5664c8fe8814dc882b21a037f6dad94739567fc",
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
