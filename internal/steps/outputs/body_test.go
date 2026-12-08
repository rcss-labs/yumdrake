package outputs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// The body of an http-request step reads outputs like a lambda-invoke payload:
// a value is JSON-escaped inside a string, so the body stays one valid JSON text.
func TestAValueInAnHTTPRequestBodyIsJSONEscapedAndTheBodyStaysValid(t *testing.T) {
	for _, value := range hostile {
		plan := manifest.StepPlan{Name: "notify", Use: "http-request", Method: "POST", URL: "https://status.example.com/api",
			Body: `{"bundle": "{steps.build.bundle}", "n": 1, "tags": ["a-{steps.build.bundle}"]}`, FillIn: []string{"body"}}
		got, lines, err := Fill(context.Background(), plan, producer(value).source, nil)
		if err != nil {
			t.Fatalf("%q: %v", value, err)
		}
		var decoded struct {
			Bundle string
			N      int
			Tags   []string
		}
		if err := json.Unmarshal([]byte(got.Body), &decoded); err != nil {
			t.Fatalf("body %s is not JSON for %q: %v", got.Body, value, err)
		}
		if decoded.Bundle != value || decoded.N != 1 || len(decoded.Tags) != 1 || decoded.Tags[0] != "a-"+value {
			t.Errorf("decoded %+v for %q (body %s): the value changed the shape of the JSON", decoded, value, got.Body)
		}
		if len(got.FillIn) != 0 || got.URL != plan.URL || got.Method != "POST" || len(lines) != 1 {
			t.Errorf("plan = %+v, lines = %v", got, lines)
		}
	}
}

func TestAnOutputOutsideAJSONStringInAnHTTPRequestBodyIsRefused(t *testing.T) {
	plan := manifest.StepPlan{Name: "notify", Use: "http-request", Body: `{"n": {steps.build.bundle}}`, FillIn: []string{"body"}}
	if _, _, err := Fill(context.Background(), plan, producer("1").source, nil); err == nil {
		t.Error("a value outside a JSON string was accepted")
	}
}
