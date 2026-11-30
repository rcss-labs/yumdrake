package spec

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidLabel(t *testing.T) {
	tests := []struct {
		label string
		want  bool
	}{
		{"dev", true},
		{"prod", true},
		{"staging-eu", true},
		{"a", true},
		{"a1", true},
		{"eu-1-", true},
		{strings.Repeat("a", 32), true},
		{"", false},
		{"Prod", false},
		{"1dev", false},
		{"-dev", false},
		{"pre prod", false},
		{strings.Repeat("a", 33), false},
		{"dev_1", false},
	}
	for _, tt := range tests {
		if got := ValidLabel(tt.label); got != tt.want {
			t.Errorf("ValidLabel(%q) = %v, want %v", tt.label, got, tt.want)
		}
	}
}

func TestEnvironmentUsesConfigFallback(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name string
		env  Environment
		want bool
	}{
		{"nil on dev", Environment{Label: "dev"}, true},
		{"nil on another label", Environment{Label: "staging-eu"}, false},
		{"explicit true on prod", Environment{Label: "prod", ConfigFallback: &yes}, true},
		{"explicit false on dev", Environment{Label: "dev", ConfigFallback: &no}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.env.UsesConfigFallback(); got != tt.want {
				t.Errorf("UsesConfigFallback() = %v, want %v", got, tt.want)
			}
		})
	}

	t.Run("a snapshot written before the field existed keeps the dev fallback", func(t *testing.T) {
		var env Environment
		old := `{"name":"d","label":"dev","aws_account":"111111111111","line":1}`
		if err := json.Unmarshal([]byte(old), &env); err != nil {
			t.Fatal(err)
		}
		if !env.UsesConfigFallback() {
			t.Error("old snapshot on dev lost its config fallback")
		}
	})
}

func TestParseFreeFormLabels(t *testing.T) {
	environmentsWith := func(extra string) []byte {
		return []byte("apiVersion: yumdrake/v1\nkind: Environments\nenvironments:\n" +
			"  - name: stage-eu\n    label: staging-eu\n    aws_account: \"111111111111\"\n" + extra)
	}

	t.Run("a custom label parses", func(t *testing.T) {
		envs, problems := ParseEnvironments("environments.yaml", environmentsWith(""))
		if len(problems) != 0 || len(envs) != 1 || envs[0].Label != "staging-eu" {
			t.Fatalf("envs = %+v, problems = %v", envs, problems)
		}
		if envs[0].ConfigFallback != nil {
			t.Errorf("omitted config_fallback must stay nil, got %v", *envs[0].ConfigFallback)
		}
	})

	t.Run("config_fallback true on a prod environment sets the flag", func(t *testing.T) {
		data := []byte("apiVersion: yumdrake/v1\nkind: Environments\nenvironments:\n" +
			"  - name: prod-1\n    label: prod\n    aws_account: \"111111111111\"\n    config_fallback: true\n")
		envs, problems := ParseEnvironments("environments.yaml", data)
		if len(problems) != 0 || len(envs) != 1 || envs[0].ConfigFallback == nil || !*envs[0].ConfigFallback {
			t.Fatalf("envs = %+v, problems = %v", envs, problems)
		}
		if !envs[0].UsesConfigFallback() {
			t.Error("explicit true on prod must turn the fallback on")
		}
	})

	t.Run("config_fallback must be a boolean", func(t *testing.T) {
		data := []byte("apiVersion: yumdrake/v1\nkind: Environments\nenvironments:\n" +
			"  - name: prod-1\n    label: prod\n    aws_account: \"111111111111\"\n    config_fallback: \"yes\"\n")
		_, problems := ParseEnvironments("environments.yaml", data)
		if len(problems) != 1 || !strings.Contains(problems[0].Message, "config_fallback") || !strings.Contains(problems[0].Message, "boolean") {
			t.Fatalf("problems = %v, want one saying config_fallback must be a boolean", problems)
		}
	})

	invalid := []struct{ fixture, label string }{
		{"env-label-uppercase", `"Prod"`},
		{"env-label-leading-digit", `"1dev"`},
		{"env-label-too-long", `"abcdefghijklmnopqrstuvwxyz0123456"`},
		{"env-label-space", `"pre prod"`},
	}
	for _, tt := range invalid {
		t.Run(tt.fixture+" is refused naming the label", func(t *testing.T) {
			problems := parseEnvironmentsProblems(tt.fixture+".yaml", readFixture(t, "invalid/"+tt.fixture+".yaml"))
			if len(problems) != 1 || !strings.Contains(problems[0].Message, "label "+tt.label+" is invalid") {
				t.Fatalf("problems = %v, want one naming label %s", problems, tt.label)
			}
		})
	}
	t.Run("an empty label is refused", func(t *testing.T) {
		problems := parseEnvironmentsProblems("env-label-empty.yaml", readFixture(t, "invalid/env-label-empty.yaml"))
		if len(problems) != 1 || !strings.Contains(problems[0].Message, "label") {
			t.Fatalf("problems = %v, want one about the label", problems)
		}
	})

	t.Run("a job may list a label no environment uses", func(t *testing.T) {
		problems := parseJobProblems("jobs/deploy-backend.yaml", readFixture(t, "valid/job-label-staging.yaml"))
		if len(problems) != 0 {
			t.Fatalf("problems = %v, want none", problems)
		}
	})
}
