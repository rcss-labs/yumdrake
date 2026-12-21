package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

const (
	maxBlockers = 20
	maxRunners  = 10
)

// blockerTools returns the tool that says what a run is waiting for.
func blockerTools(d Deps) []Tool {
	return []Tool{getRunBlockersTool{d}}
}

type getRunBlockersTool struct{ deps Deps }

func (getRunBlockersTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_run_blockers",
		Description: "Say what a run that has not finished is waiting for: locks and the run that holds them, an approval and who may give it, a freeze or change window, runner capacity, or a step that has gone silent.",
		Schema:      json.RawMessage(runsGetSchema),
	}
}

type blockersWire struct {
	RunID                  int64            `json:"run_id"`
	State                  string           `json:"state"`
	WaitReason             string           `json:"wait_reason"`
	StateChangedAt         string           `json:"state_changed_at"`
	InStateSeconds         int64            `json:"in_state_seconds"`
	LegsAhead              int              `json:"legs_ahead"`
	Blockers               []map[string]any `json:"blockers"`
	Runners                []blockersRunner `json:"runners"`
	FreeSlots              int              `json:"free_slots"`
	QueuedLegs             int              `json:"queued_legs"`
	OldestQueuedAt         *string          `json:"oldest_queued_at"`
	RunnerGoneAfterSeconds int64            `json:"runner_gone_after_seconds"`
}

type blockersRunner struct {
	ID          string `json:"id"`
	Concurrency int    `json:"concurrency"`
	Busy        int    `json:"busy"`
	LastSeenAt  string `json:"last_seen_at"`
}

func (t getRunBlockersTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in runsGetArgs
	if err := runsDecode(args, &in); err != nil {
		return runsBadArguments(err)
	}
	if err := runsCheckRunID(in.RunID); err != nil {
		return runsBadArguments(err)
	}
	var answer blockersWire
	if err := t.deps.API.Get(ctx, fmt.Sprintf("/api/v1/runs/%d/blockers", in.RunID), nil, &answer); err != nil {
		return runsFailure(ctx, err)
	}
	label, err := t.deps.Labels.LabelOfRun(ctx, in.RunID)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, StatusError, ctx.Err()
		}
		label = UnknownLabel
	}
	var result Result
	blockers, note := CapList(answer.Blockers, maxBlockers)
	if note != "" {
		result.Notes = append(result.Notes, note)
	}
	runners, note := CapList(answer.Runners, maxRunners)
	if note != "" {
		result.Notes = append(result.Notes, note)
	}
	handles := []string{RunHandle(in.RunID)}
	shapedBlockers := make([]map[string]any, 0, len(blockers))
	for _, blocker := range blockers {
		for _, key := range []string{"summary", "rule"} {
			if text, ok := blocker[key].(string); ok {
				blocker[key] = Clip(text, MaxDetailChars)
			}
		}
		for _, key := range []string{"blocking_run_id", "child_run_id"} {
			if id, ok := blocker[key].(float64); ok && id >= 1 {
				if handle := RunHandle(int64(id)); !slices.Contains(handles, handle) {
					handles = append(handles, handle)
				}
			}
		}
		shapedBlockers = append(shapedBlockers, blocker)
	}
	shapedRunners := make([]map[string]any, 0, len(runners))
	for _, runner := range runners {
		shapedRunners = append(shapedRunners, map[string]any{
			"id": runner.ID, "concurrency": runner.Concurrency, "busy": runner.Busy, "last_seen_at": runner.LastSeenAt,
		})
	}
	result.Rows = []Row{{Label: label, Handles: handles, Fields: map[string]any{
		"run_id": answer.RunID, "state": answer.State, "wait_reason": Clip(answer.WaitReason, MaxDetailChars),
		"state_changed_at": answer.StateChangedAt, "in_state_seconds": answer.InStateSeconds,
		"legs_ahead": answer.LegsAhead, "queued_legs": answer.QueuedLegs, "oldest_queued_at": answer.OldestQueuedAt,
		"free_slots": answer.FreeSlots, "runner_gone_after_seconds": answer.RunnerGoneAfterSeconds,
		"runners": shapedRunners, "blockers": shapedBlockers,
	}}}
	return result, StatusOK, nil
}
