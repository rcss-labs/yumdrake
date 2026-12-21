package handoff

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func failedInput() Input {
	return Input{
		Run: Run{
			ID: 4812, Kind: "deploy", Job: "roll-backends", JobName: "Roll backends", Environment: "prod", Label: "production",
			State: "failed", EndReason: "step deploy failed for billing", RequestedBy: "Dana", Via: "web",
			JobCommit: "abc1234", InventoryCommit: "def5678", CreatedAt: "2026-12-01T10:00:00Z", FinishedAt: "2026-12-01T10:05:00Z",
		},
		Steps: []Step{{Name: "deploy", Use: "ecs-deploy"}},
		Legs: []Leg{
			{Step: "deploy", Service: "billing", Version: "1.4.2", State: "failed", FailureShort: "task failed to start", FailureDetail: "CannotPullContainerError: image not found", Log: lines("billing", 5)},
			{Step: "deploy", Service: "ledger", Version: "2.0.0", State: "succeeded"},
		},
		Plan:     "billing 1.4.1 -> 1.4.2",
		JobYAML:  "name: roll-backends\nsteps: []\n",
		Services: []Service{{Name: "billing", YAML: "ecs_service: billing-svc\n"}},
		Policy:   Policy{},
	}
}

func lines(prefix string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s line %d", prefix, i+1)
	}
	return out
}

func fileNamed(t *testing.T, b Bundle, name string) (string, bool) {
	t.Helper()
	for _, f := range b.Files {
		if f.Name == name {
			return f.Content, true
		}
	}
	return "", false
}

func TestBuildHasEverySectionInPromptAndFiles(t *testing.T) {
	b := Build(failedInput())
	for _, want := range []string{"4812", "roll-backends", "prod", "task failed to start", "CannotPullContainerError", "billing line 5", "billing 1.4.1 -> 1.4.2", "name: roll-backends", "ecs_service: billing-svc"} {
		if !strings.Contains(b.Prompt, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	for name, want := range map[string]string{
		"run.md": "roll-backends", "steps.md": "CannotPullContainerError", "failed-step-log.txt": "billing line 5",
		"plan.txt": "billing 1.4.1 -> 1.4.2", "job.yaml": "name: roll-backends", "services.md": "ecs_service: billing-svc",
	} {
		content, ok := fileNamed(t, b, name)
		if !ok || !strings.Contains(content, want) {
			t.Errorf("file %s = %q (found %v), want it to contain %q", name, content, ok, want)
		}
	}
	if b.Truncated {
		t.Error("a small run is not truncated")
	}
	if !strings.Contains(b.Headline, "4812") || !strings.Contains(b.Headline, "failed") {
		t.Errorf("headline = %q", b.Headline)
	}
	if !strings.Contains(strings.ToLower(b.Prompt), "do not change") {
		t.Error("the prompt must tell Claude Code not to change infrastructure")
	}
}

func TestBuildKeepsOnlyTheLogTail(t *testing.T) {
	in := failedInput()
	in.Legs[0].Log = lines("billing", 500)
	b := Build(in)
	log, _ := fileNamed(t, b, "failed-step-log.txt")
	if strings.Contains(log, "billing line 300\n") || !strings.Contains(log, "billing line 500") || !strings.Contains(log, "billing line 301") {
		t.Errorf("want the last %d lines (301..500), got:\n%s", LogTailLines, log)
	}
}

func TestBuildPromptStaysWithinTheLimitAndCutsLogsFirst(t *testing.T) {
	in := failedInput()
	long := strings.Repeat("x", 900)
	in.Legs[0].Log = make([]string, LogTailLines)
	for i := range in.Legs[0].Log {
		in.Legs[0].Log[i] = fmt.Sprintf("%03d %s", i, long)
	}
	in.Plan = strings.Repeat("plan line\n", 100)
	b := Build(in)
	if len(b.Prompt) > MaxPromptChars {
		t.Fatalf("prompt has %d chars, limit %d", len(b.Prompt), MaxPromptChars)
	}
	if !b.Truncated {
		t.Error("Truncated must be set when the prompt was cut")
	}
	if !strings.Contains(b.Prompt, "199 ") || strings.Contains(b.Prompt, "\n000 ") {
		t.Error("the log is cut from its start: the newest lines stay")
	}
	if !strings.Contains(b.Prompt, strings.Repeat("plan line\n", 100)) || !strings.Contains(b.Prompt, "CannotPullContainerError") {
		t.Error("the plan and the failure are kept while the log is cut")
	}
	if !strings.Contains(b.Prompt, "cut") {
		t.Error("the prompt says that something was cut")
	}
}

func TestBuildCutsMultiByteTextOnCharacterBoundaries(t *testing.T) {
	in := failedInput()
	in.JobYAML = strings.Repeat("é", MaxPromptChars)
	b := Build(in)
	if !utf8Valid(b.Prompt) {
		t.Error("the prompt is not valid UTF-8")
	}
	for _, f := range b.Files {
		if !utf8Valid(f.Content) {
			t.Errorf("%s is not valid UTF-8", f.Name)
		}
	}
}

func TestBuildSendNoneGivesStatusOnly(t *testing.T) {
	in := failedInput()
	in.Policy = Policy{SendNone: true}
	b := Build(in)
	if len(b.Files) != 2 {
		t.Fatalf("files = %v, want run.md and steps.md only", names(b))
	}
	all := b.Prompt
	for _, f := range b.Files {
		all += f.Content
	}
	for _, secret := range []string{"CannotPullContainerError", "task failed to start", "billing line", "billing 1.4.1", "name: roll-backends", "ecs_service", "step deploy failed for billing"} {
		if strings.Contains(all, secret) {
			t.Errorf("send none leaked %q", secret)
		}
	}
	if !strings.Contains(all, "failed") || !strings.Contains(all, "billing") {
		t.Error("states and service names stay")
	}
	if !strings.Contains(strings.ToLower(b.Prompt), "not sent") && !strings.Contains(strings.ToLower(b.Prompt), "not included") {
		t.Error("the prompt says why the details are missing")
	}
}

func TestBuildRedactsWhenAsked(t *testing.T) {
	in := failedInput()
	in.Policy = Policy{Redact: true}
	in.Legs[0].Log = []string{"connect to 10.1.2.3 failed for ops@example.com", "key AKIAABCDEFGHIJKLMNOP", "arn:aws:iam::123456789012:role/x"}
	in.JobYAML = "host: db.internal.example.com\n"
	b := Build(in)
	all := b.Prompt
	for _, f := range b.Files {
		all += f.Content
	}
	for _, leaked := range []string{"10.1.2.3", "ops@example.com", "AKIAABCDEFGHIJKLMNOP", "123456789012", "db.internal.example.com"} {
		if strings.Contains(all, leaked) {
			t.Errorf("redacted output still has %q", leaked)
		}
	}
	if !strings.Contains(all, "ip-1") || !strings.Contains(all, "[credential removed]") {
		t.Errorf("placeholders missing:\n%s", all)
	}
	// The same value gets the same placeholder in the prompt and in each file.
	in.Policy = Policy{}
	plain := Build(in)
	if !strings.Contains(plain.Prompt, "10.1.2.3") {
		t.Error("without redact the log is left alone")
	}
}

func TestBuildWithoutViewLogsOmitsLogsAndSaysSo(t *testing.T) {
	in := failedInput()
	in.LogsDenied = true
	b := Build(in)
	if _, ok := fileNamed(t, b, "failed-step-log.txt"); ok {
		t.Error("no log file without view_logs")
	}
	if strings.Contains(b.Prompt, "billing line") {
		t.Error("log text leaked")
	}
	if !strings.Contains(b.Prompt, "view_logs") {
		t.Error("the prompt notes that logs were left out for lack of permission")
	}
	if !strings.Contains(b.Prompt, "CannotPullContainerError") {
		t.Error("the failure reason is not a log and stays")
	}
}

func TestBuildStuckRunStillGetsABundle(t *testing.T) {
	in := failedInput()
	in.Run.State, in.Run.WaitReason, in.Run.EndReason = "waiting_approval", "waiting for approval from ops", ""
	in.Legs = nil
	b := Build(in)
	if !strings.Contains(b.Prompt, "waiting for approval from ops") || !strings.Contains(b.Headline, "waiting_approval") {
		t.Errorf("stuck run: headline %q prompt %q", b.Headline, b.Prompt)
	}
}

func names(b Bundle) []string {
	var out []string
	for _, f := range b.Files {
		out = append(out, f.Name)
	}
	return out
}

func utf8Valid(s string) bool { return utf8.ValidString(s) }
