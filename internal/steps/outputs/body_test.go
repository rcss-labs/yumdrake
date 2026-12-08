package outputs

import (
	"context"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

func TestAnOutputOutsideAJSONStringInAnHTTPRequestBodyIsRefused(t *testing.T) {
	plan := manifest.StepPlan{Name: "notify", Use: "http-request", Body: `{"n": {steps.build.bundle}}`, FillIn: []string{"body"}}
	if _, _, err := Fill(context.Background(), plan, producer("1").source, nil); err == nil {
		t.Error("a value outside a JSON string was accepted")
	}
}
