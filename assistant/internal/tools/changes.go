package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

// changesTools returns get_run_changes, which asks the orchestrator what differs between a run and the last one that worked.
func changesTools(d Deps) []Tool { return []Tool{runsChangesTool{deps: d}} }

type runsChangesTool struct{ deps Deps }

const runsChangesSchema = `{"type":"object","properties":{"run_id":{"type":"integer","minimum":1},"since_run_id":{"type":"integer","minimum":1,"description":"Compare with this run instead of the last successful run of the same job and environment."}},"required":["run_id"],"additionalProperties":false}`

type runsChangesArgs struct {
	RunID      int64  `json:"run_id"`
	SinceRunID *int64 `json:"since_run_id"`
}

func (runsChangesTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_run_changes",
		Description: "Compare a run with the last successful run of the same job and environment: versions, job file, inventory, config files, inputs, who started and approved, and runners.",
		Schema:      json.RawMessage(runsChangesSchema),
	}
}

// runsChangesWire is the part of the orchestrator's answer the tool reads itself; everything else is passed on as it is.
type runsChangesWire struct {
	RunID     int64  `json:"run_id"`
	Label     string `json:"label"`
	BaseRunID int64  `json:"base_run_id"`
	BaseFound bool   `json:"base_found"`
	BaseNote  string `json:"base_note"`
}

func (t runsChangesTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in runsChangesArgs
	if err := runsDecode(args, &in); err != nil {
		return runsBadArguments(err)
	}
	if err := runsCheckRunID(in.RunID); err != nil {
		return runsBadArguments(err)
	}
	query := url.Values{}
	if in.SinceRunID != nil {
		if *in.SinceRunID < 1 {
			return runsBadArguments(errors.New("since_run_id must be a positive integer"))
		}
		query.Set("since", strconv.FormatInt(*in.SinceRunID, 10))
	}
	var raw json.RawMessage
	if err := t.deps.API.Get(ctx, fmt.Sprintf("/api/v1/runs/%d/changes", in.RunID), query, &raw); err != nil {
		return runsFailure(ctx, err)
	}
	var head runsChangesWire
	var fields map[string]any
	if json.Unmarshal(raw, &head) != nil || json.Unmarshal(raw, &fields) != nil {
		return Result{Notes: []string{"the API could not be read"}}, StatusError, nil
	}
	delete(fields, "label")
	delete(fields, "base_note")
	handles := []string{RunHandle(in.RunID)}
	var res Result
	if head.BaseFound {
		handles = append(handles, RunHandle(head.BaseRunID))
	} else {
		delete(fields, "base_run_id")
		if head.BaseNote != "" {
			res.Notes = append(res.Notes, head.BaseNote)
		}
	}
	res.Rows = []Row{{Label: head.Label, Handles: handles, Fields: fields}}
	return res, StatusOK, nil
}
