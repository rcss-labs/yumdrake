package tools

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

type recordingAPI struct {
	calls []string
}

func (api *recordingAPI) Get(_ context.Context, path string, query url.Values, _ any) error {
	api.calls = append(api.calls, path+"?"+query.Encode())
	return nil
}

func proposeTool(t *testing.T, api APIClient) Tool {
	t.Helper()
	tools := proposeTools(Deps{API: api})
	if len(tools) != 1 {
		t.Fatalf("proposeTools returned %d tools, want 1", len(tools))
	}
	return tools[0]
}

func TestProposeDefsAreValidSchemas(t *testing.T) {
	for _, tool := range proposeTools(Deps{API: &recordingAPI{}}) {
		var schema map[string]any
		if err := json.Unmarshal(tool.Def().Schema, &schema); err != nil {
			t.Fatalf("%s: schema is not JSON: %v", tool.Def().Name, err)
		}
		if schema["additionalProperties"] != false {
			t.Errorf("%s: additionalProperties is not false", tool.Def().Name)
		}
	}
}

func TestProposeMakesNoRequest(t *testing.T) {
	api := &recordingAPI{}
	tool := proposeTool(t, api)
	calls := []string{
		`{"kind":"run","job_id":7,"environment":"staging","reason":"ship the fix"}`,
		`{"kind":"rerun_failed","run_id":4812,"reason":"retry the failed legs"}`,
		`{"kind":"cancel","run_id":4812,"reason":"stuck"}`,
	}
	for _, args := range calls {
		if _, _, err := tool.Run(context.Background(), json.RawMessage(args)); err != nil {
			t.Fatalf("Run(%s): %v", args, err)
		}
	}
	if len(api.calls) != 0 {
		t.Errorf("propose_action made requests: %v", api.calls)
	}
}

func TestProposeShape(t *testing.T) {
	tool := proposeTool(t, &recordingAPI{})
	res, status, err := tool.Run(context.Background(), json.RawMessage(
		`{"kind":"run","job_id":7,"environment":"staging","reason":"ship the fix"}`))
	if err != nil || status != StatusOK {
		t.Fatalf("Run: status %q, err %v", status, err)
	}
	if len(res.Rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(res.Rows))
	}
	row := res.Rows[0]
	if row.Label != "" {
		t.Errorf("label = %q, want empty", row.Label)
	}
	if row.Fields["proposed"] != true || row.Fields["kind"] != "run" {
		t.Errorf("fields = %v, want proposed and kind run", row.Fields)
	}
}

func TestProposalOfReadsCard(t *testing.T) {
	tool := proposeTool(t, &recordingAPI{})
	res, _, _ := tool.Run(context.Background(), json.RawMessage(
		`{"kind":"run","job_id":7,"environment":"staging","reason":"ship the fix"}`))
	card, ok := ProposalOf(res)
	if !ok {
		t.Fatal("ProposalOf: no proposal in a run result")
	}
	if card.Kind != "run" || card.JobID == nil || *card.JobID != 7 || card.RunID != nil {
		t.Errorf("run card = %+v, want job 7 and no run", card)
	}
	if card.Params["environment"] != "staging" || card.Reason != "ship the fix" {
		t.Errorf("run card params %v reason %q", card.Params, card.Reason)
	}

	res, _, _ = tool.Run(context.Background(), json.RawMessage(
		`{"kind":"cancel","run_id":4812,"reason":"stuck"}`))
	card, ok = ProposalOf(res)
	if !ok || card.Kind != "cancel" || card.RunID == nil || *card.RunID != 4812 || card.JobID != nil {
		t.Errorf("cancel card = %+v ok %v, want run 4812 and no job", card, ok)
	}
	if card.Params == nil || len(card.Params) != 0 {
		t.Errorf("cancel params = %v, want empty non-nil map", card.Params)
	}
}

func TestProposeBadArguments(t *testing.T) {
	long := strings.Repeat("r", 301)
	bad := []string{
		`{"kind":"run","environment":"staging","reason":"x"}`,
		`{"kind":"run","job_id":7,"reason":"x"}`,
		`{"kind":"rerun_failed","reason":"x"}`,
		`{"kind":"cancel","run_id":4812,"job_id":7,"reason":"x"}`,
		`{"kind":"delete","run_id":4812,"reason":"x"}`,
		`{"kind":"cancel","run_id":4812,"reason":""}`,
		`{"kind":"cancel","run_id":4812,"reason":"` + long + `"}`,
		`{"kind":"cancel","run_id":4812,"reason":"x","extra":1}`,
	}
	api := &recordingAPI{}
	tool := proposeTool(t, api)
	for _, args := range bad {
		res, status, err := tool.Run(context.Background(), json.RawMessage(args))
		if err != nil {
			t.Errorf("%s: Go error %v", args, err)
		}
		if status != StatusError || len(res.Rows) != 0 || len(res.Notes) == 0 {
			t.Errorf("%s: status %q rows %d notes %v, want StatusError with a note", args, status, len(res.Rows), res.Notes)
		}
	}
	if len(api.calls) != 0 {
		t.Errorf("bad arguments made requests: %v", api.calls)
	}
}
