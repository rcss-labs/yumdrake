package deploy

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const (
	demoOverlayFile  = "compose/compose.demo.yaml"
	demoEnvFile      = "compose/demo/demo.env"
	demoScriptsFile  = "compose/demo/assistant-scripts.json"
	demoScriptsMount = "./demo/assistant-scripts.json:/demo/assistant-scripts.json:ro"
)

type demoOverlayDoc struct {
	Services map[string]demoOverlayService `yaml:"services"`
}

type demoOverlayService struct {
	Build struct {
		Context    string `yaml:"context"`
		Dockerfile string `yaml:"dockerfile"`
	} `yaml:"build"`
	Profiles    any            `yaml:"profiles"`
	Environment map[string]any `yaml:"environment"`
	Volumes     []string       `yaml:"volumes"`
	DependsOn   map[string]any `yaml:"depends_on"`
}

func loadDemoOverlay(t *testing.T) demoOverlayDoc {
	t.Helper()
	var doc demoOverlayDoc
	if err := yaml.Unmarshal([]byte(readFile(t, demoOverlayFile)), &doc); err != nil {
		t.Fatalf("parse %s: %v", demoOverlayFile, err)
	}
	return doc
}

func TestDemoRunsTheAssistantWithTheFakeProviderOnly(t *testing.T) {
	doc := loadDemoOverlay(t)
	overlay := readFile(t, demoOverlayFile)

	assistant, ok := doc.Services["assistant"]
	if !ok {
		t.Fatalf("%s has no assistant service", demoOverlayFile)
	}
	if !regexp.MustCompile(`(?m)^\s*profiles: !reset \[\]\s*$`).MatchString(overlay) {
		t.Errorf("the demo's assistant does not clear its profile (want profiles: !reset [])")
	}
	if got := assistant.Environment["YUMDRAKE_ASSISTANT_ALLOW_FAKE"]; fmt.Sprint(got) != "true" {
		t.Errorf("the demo's assistant has YUMDRAKE_ASSISTANT_ALLOW_FAKE %v, want true", got)
	}
	if got := assistant.Environment["YUMDRAKE_ASSISTANT_FAKE_SCRIPTS"]; fmt.Sprint(got) != "/demo/assistant-scripts.json" {
		t.Errorf("the demo's assistant has YUMDRAKE_ASSISTANT_FAKE_SCRIPTS %v, want /demo/assistant-scripts.json", got)
	}
	// The demo builds every image from the checkout; without a build the assistant's image would be pulled
	// from YUMDRAKE_IMAGE_REPO, which the demo (and demo-check) never publishes, and the stack never starts.
	if assistant.Build.Context != "../.." || assistant.Build.Dockerfile != "deploy/docker/assistant.Dockerfile" {
		t.Errorf("the demo's assistant builds from %q with %q, want ../.. and deploy/docker/assistant.Dockerfile",
			assistant.Build.Context, assistant.Build.Dockerfile)
	}
	if !containsString(assistant.Volumes, demoScriptsMount) {
		t.Errorf("the demo's assistant volumes %v do not mount the scripts read-only (%s)", assistant.Volumes, demoScriptsMount)
	}

	orchestrator := doc.Services["orchestrator"]
	if got := orchestrator.Environment["YUMDRAKE_ASSISTANT_ALLOW_FAKE"]; fmt.Sprint(got) != "true" {
		t.Errorf("the demo's orchestrator has YUMDRAKE_ASSISTANT_ALLOW_FAKE %v, want true", got)
	}
	if got := orchestrator.Environment["YUMDRAKE_ASSISTANT_URL"]; fmt.Sprint(got) != "http://assistant:8090" {
		t.Errorf("the demo's orchestrator has YUMDRAKE_ASSISTANT_URL %v, want http://assistant:8090", got)
	}
	if _, ok := doc.Services["demo"].DependsOn["assistant"]; !ok {
		t.Errorf("the demo helper does not wait for the assistant, so seeding its settings can fail")
	}

	if strings.Contains(overlay, "_API_KEY") || strings.Contains(readFile(t, demoEnvFile), "_API_KEY") {
		t.Errorf("the demo names a provider key variable; the demo must use the fake provider only")
	}
}

type demoScriptEvent struct {
	Kind       int                      `json:"Kind"`
	Text       string                   `json:"Text"`
	ToolCall   any                      `json:"ToolCall"`
	StopReason string                   `json:"StopReason"`
	Usage      *struct{ In, Out int64 } `json:"Usage"`
}

type demoScriptsDoc struct {
	Scripts []struct {
		Match string              `json:"match"`
		Calls [][]demoScriptEvent `json:"calls"`
	} `json:"scripts"`
	Default [][]demoScriptEvent `json:"default"`
}

// The provider.EventKind values in the order they are declared (text, tool call, opaque, usage, stop),
// and the provider.StopReason values. The demo's scripts may use only these.
var (
	demoKnownEventKinds  = []int{1, 2, 3, 4, 5}
	demoKnownStopReasons = []string{"end", "tool_use", "max_output", "refusal"}
	demoEventTextKind    = 1
	demoEventToolKind    = 2
	demoEventStopKind    = 5
)

func TestDemoScriptsParse(t *testing.T) {
	var doc demoScriptsDoc
	if err := json.Unmarshal([]byte(readFile(t, demoScriptsFile)), &doc); err != nil {
		t.Fatalf("parse %s: %v", demoScriptsFile, err)
	}

	var matches []string
	for _, script := range doc.Scripts {
		matches = append(matches, script.Match)
	}
	wantMatches := []string{"Explain why this run failed", "Summarise this plan"}
	if fmt.Sprint(matches) != fmt.Sprint(wantMatches) {
		t.Errorf("the scripts match %q, want %q", matches, wantMatches)
	}
	if len(doc.Default) == 0 {
		t.Fatal("the scripts have no default")
	}

	check := func(name string, calls [][]demoScriptEvent) {
		if len(calls) == 0 {
			t.Errorf("%s has no calls", name)
		}
		for i, call := range calls {
			if len(call) == 0 {
				t.Errorf("%s call %d is empty", name, i)
				continue
			}
			for _, event := range call {
				if !containsInt(demoKnownEventKinds, event.Kind) {
					t.Errorf("%s call %d has event kind %d, which provider.Event does not know", name, i, event.Kind)
				}
				if event.Kind == demoEventToolKind || event.ToolCall != nil {
					t.Errorf("%s call %d makes a tool call; the demo's answers are plain text", name, i)
				}
				if event.Kind == demoEventStopKind && !containsString(demoKnownStopReasons, event.StopReason) {
					t.Errorf("%s call %d has stop reason %q, which provider.StopReason does not know", name, i, event.StopReason)
				}
			}
			last := call[len(call)-1]
			if last.Kind != demoEventStopKind || last.StopReason != "end" {
				t.Errorf("%s call %d does not end with a stop of reason end", name, i)
			}
		}
	}
	for _, script := range doc.Scripts {
		check(script.Match, script.Calls)
	}
	check("default", doc.Default)

	summary := doc.Scripts[1].Calls[0]
	if len(summary) == 0 || summary[0].Kind != demoEventTextKind || !strings.HasPrefix(summary[0].Text, "RISK: medium: ") {
		t.Errorf("the plan summary does not start with the line %q", "RISK: medium: ")
	}
}

func TestDemoValuesAreObviousFakes(t *testing.T) {
	env := readFile(t, demoEnvFile)
	for _, name := range []string{"YUMDRAKE_ASSISTANT_SHARED_KEY", "YUMDRAKE_ASSISTANT_DATABASE_PASSWORD"} {
		match := regexp.MustCompile(`(?m)^` + name + `=(.*)$`).FindStringSubmatch(env)
		if match == nil {
			t.Errorf("%s: %s is not set", demoEnvFile, name)
			continue
		}
		if !strings.Contains(match[1], "demo") {
			t.Errorf("%s: %s is not an obvious demo value (it must contain demo)", demoEnvFile, name)
		}
	}
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

func containsInt(values []int, want int) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
