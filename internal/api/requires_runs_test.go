package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestEngineErrorRequires(t *testing.T) {
	requiresErr := &engine.RequiresError{Unmet: []engine.RequiresUnmet{{
		Entry:  0,
		Header: "This run needs deploy-backends to have succeeded in staging first (requires):",
		Items:  []string{"api 1.4.2: no run of deploy-backends in staging has deployed it"},
	}, {
		Entry:  1,
		Header: "This run needs migrate to have succeeded in staging first (requires):",
		Items:  []string{"web 2.0.0: no run of migrate in staging has deployed it", "worker 2.0.0: the run failed"},
	}}}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/jobs/1/runs", nil)
	(&server{}).engineError(rec, req, fmt.Errorf("create: %w", requiresErr))

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusConflict, rec.Body.String())
	}
	var body struct {
		Error struct {
			Code     string        `json:"code"`
			Message  string        `json:"message"`
			Problems spec.Problems `json:"problems"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
	if body.Error.Code != codeConflict {
		t.Errorf("code = %q, want %q", body.Error.Code, codeConflict)
	}
	if body.Error.Message != "the run is not allowed by requires" {
		t.Errorf("message = %q", body.Error.Message)
	}
	var messages []string
	for _, problem := range body.Error.Problems {
		messages = append(messages, problem.Message)
	}
	if want := requiresErr.Lines(); !reflect.DeepEqual(messages, want) {
		t.Errorf("problem messages = %q, want one per line %q", messages, want)
	}
}
