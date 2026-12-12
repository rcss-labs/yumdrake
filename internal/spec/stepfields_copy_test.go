package spec

import (
	"strings"
	"testing"
)

func TestExpandReportsAMapFieldItWouldOnlyFillInACopy(t *testing.T) {
	step := Step{Use: "git-checkout", Ref: "main", Inputs: map[string]string{"a": "{service}"}}
	_, err := step.Expand(map[string]string{"service": "api"})
	if err == nil || !strings.Contains(err.Error(), "inputs a") {
		t.Fatalf("Expand error = %v, want one naming inputs a", err)
	}
}
