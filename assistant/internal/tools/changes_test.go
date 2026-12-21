package tools

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

func changesRun(t *testing.T, api APIClient, args string) (Result, Status) {
	t.Helper()
	res, status, err := changesTools(Deps{API: api, Labels: fakeRunsLabels{}})[0].Run(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("get_run_changes returned a Go error: %v", err)
	}
	return res, status
}

func changesAssertRefusal(t *testing.T, apiErr *APIError, wantStatus Status, wantNote string) {
	t.Helper()
	res, status := changesRun(t, &fakeRunsAPI{err: apiErr}, `{"run_id":4812}`)
	if status != wantStatus || len(res.Rows) != 0 || !reflect.DeepEqual(res.Notes, []string{wantNote}) {
		t.Errorf("status %s, rows %d, notes %q; want %s, none, %q", status, len(res.Rows), res.Notes, wantStatus, wantNote)
	}
}

func TestGetRunChangesRequest(t *testing.T) {
	api := &fakeRunsAPI{fixture: "get_run_changes.json"}
	changesRun(t, api, `{"run_id":4812}`)
	changesRun(t, api, `{"run_id":4812,"since_run_id":4700}`)
	want := []runsCall{
		{path: "/api/v1/runs/4812/changes", query: ""},
		{path: "/api/v1/runs/4812/changes", query: "since=4700"},
	}
	if !reflect.DeepEqual(api.calls, want) {
		t.Errorf("calls = %+v, want %+v", api.calls, want)
	}
}

func TestGetRunChangesShape(t *testing.T) {
	res, status := changesRun(t, &fakeRunsAPI{fixture: "get_run_changes.json"}, `{"run_id":4812}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	runsAssertGolden(t, res, "get_run_changes.golden.json")
}

func TestGetRunChangesWithoutABaseSaysSoAndCitesOnlyTheRun(t *testing.T) {
	res, status := changesRun(t, &fakeRunsAPI{fixture: "get_run_changes_nobase.json"}, `{"run_id":4812}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	runsAssertGolden(t, res, "get_run_changes_nobase.golden.json")
}

func TestGetRunChangesRefusals(t *testing.T) {
	changesAssertRefusal(t, &APIError{Status: 403, Code: "forbidden", Message: "the assistant may not read this"}, StatusDenied, "403 from the API: the assistant may not read this")
	changesAssertRefusal(t, &APIError{Status: 403, Code: "data_policy", Message: "prod data is not sent to this provider"}, StatusPolicy, "prod data is not sent to this provider")
	for _, args := range []string{`{}`, `{"run_id":0}`, `{"run_id":4812,"since_run_id":0}`, `{"run_id":4812,"extra":1}`} {
		api := &fakeRunsAPI{fixture: "get_run_changes.json"}
		if _, status := changesRun(t, api, args); status != StatusError || len(api.calls) != 0 {
			t.Errorf("%s: status %s with %d calls, want a bad-arguments error and no call", args, status, len(api.calls))
		}
	}
}
