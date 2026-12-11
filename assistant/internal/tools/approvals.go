package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"net/http"
)

// approvalTools returns the approvals, queue and freezes reads.
func approvalTools(d Deps) []Tool {
	return []Tool{
		listApprovalsTool{d},
		getQueueTool{d},
		listFreezesTool{d},
	}
}

// noArgumentsSchema is the schema of a tool that takes no arguments.
const noArgumentsSchema = `{"type":"object","properties":{},"additionalProperties":false,"required":[]}`

// decodeNoArguments refuses any argument: these tools take none.
func decodeNoArguments(args json.RawMessage) error {
	if len(bytes.TrimSpace(args)) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&fields); err != nil {
		return err
	}
	for name := range fields {
		return fmt.Errorf("unknown argument %q", name)
	}
	return nil
}

// approvalFailure turns a failed read into the result the recipe names: a 403 is denied or policy, a 404 or any other
// status is an error. A failure that is not an APIError is a cancelled context (returned as a Go error) or an
// unreachable API.
func approvalFailure(ctx context.Context, err error) (Result, Status, error) {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		if ctx.Err() != nil {
			return Result{}, StatusError, ctx.Err()
		}
		return Result{Notes: []string{"the API could not be reached"}}, StatusError, nil
	}
	switch {
	case apiErr.Status == http.StatusForbidden && apiErr.Code == "data_policy":
		return Result{Notes: []string{apiErr.Message}}, StatusPolicy, nil
	case apiErr.Status == http.StatusForbidden:
		return Result{Notes: []string{"403 from the API: " + apiErr.Message}}, StatusDenied, nil
	case apiErr.Status == http.StatusNotFound:
		return Result{Notes: []string{"not found"}}, StatusError, nil
	default:
		return Result{Notes: []string{fmt.Sprintf("the API answered %d", apiErr.Status)}}, StatusError, nil
	}
}

// labelOfRunCache looks up each run's label once per call; a failed lookup or an unknown run is UnknownLabel.
type labelOfRunCache struct {
	lookup LabelLookup
	labels map[int64]string
}

func newLabelOfRunCache(lookup LabelLookup) *labelOfRunCache {
	return &labelOfRunCache{lookup: lookup, labels: map[int64]string{}}
}

func (c *labelOfRunCache) of(ctx context.Context, runID int64) string {
	if label, ok := c.labels[runID]; ok {
		return label
	}
	label, err := c.lookup.LabelOfRun(ctx, runID)
	if err != nil || label == "" {
		label = UnknownLabel
	}
	c.labels[runID] = label
	return label
}

// listApprovalsTool lists the runs waiting for approval.
type listApprovalsTool struct{ deps Deps }

func (listApprovalsTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "list_approvals",
		Description: "List the runs waiting for approval, with who requested them and whether you may approve them.",
		Schema:      json.RawMessage(noArgumentsSchema),
	}
}

type approvalsAnswer struct {
	Approvals []approvalAnswerItem `json:"approvals"`
}

type approvalAnswerItem struct {
	RunID           int64  `json:"run_id"`
	JobID           string `json:"job_id"`
	Environment     string `json:"environment"`
	Label           string `json:"label"`
	RequestedByName string `json:"requested_by_name"`
	RequestedAt     string `json:"requested_at"`
	CanApprove      bool   `json:"can_approve"`
}

func (t listApprovalsTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	if err := decodeNoArguments(args); err != nil {
		return Result{Notes: []string{"bad arguments: " + err.Error()}}, StatusError, nil
	}
	var answer approvalsAnswer
	if err := t.deps.API.Get(ctx, "/api/v1/approvals", nil, &answer); err != nil {
		return approvalFailure(ctx, err)
	}
	var result Result
	for _, item := range answer.Approvals {
		result.Rows = append(result.Rows, Row{
			Label:   item.Label,
			Handles: []string{RunHandle(item.RunID)},
			Fields: map[string]any{
				"run_id": item.RunID, "job_id": item.JobID, "environment": item.Environment,
				"requested_by_name": item.RequestedByName, "requested_at": item.RequestedAt, "can_approve": item.CanApprove,
			},
		})
	}
	return result, StatusOK, nil
}

// getQueueTool lists the runs waiting for a runner and the locks held.
type getQueueTool struct{ deps Deps }

func (getQueueTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_queue",
		Description: "Show the runs waiting in the queue, why each waits, and the locks currently held.",
		Schema:      json.RawMessage(noArgumentsSchema),
	}
}

type queueAnswer struct {
	Runs  []queueAnswerRun  `json:"runs"`
	Locks []queueAnswerLock `json:"locks"`
}

type queueAnswerRun struct {
	ID             int64  `json:"id"`
	Environment    string `json:"environment"`
	Label          string `json:"label"`
	WaitReason     string `json:"wait_reason"`
	BlockedByRunID *int64 `json:"blocked_by_run_id"`
}

type queueAnswerLock struct {
	Resource string `json:"resource"`
	RunID    int64  `json:"run_id"`
}

func (t getQueueTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	if err := decodeNoArguments(args); err != nil {
		return Result{Notes: []string{"bad arguments: " + err.Error()}}, StatusError, nil
	}
	var answer queueAnswer
	if err := t.deps.API.Get(ctx, "/api/v1/queue", nil, &answer); err != nil {
		return approvalFailure(ctx, err)
	}
	var result Result
	for _, run := range answer.Runs {
		result.Rows = append(result.Rows, Row{
			Label:   run.Label,
			Handles: []string{RunHandle(run.ID)},
			Fields: map[string]any{
				"id": run.ID, "environment": run.Environment,
				"wait_reason": Clip(run.WaitReason, MaxDetailChars), "blocked_by_run_id": run.BlockedByRunID,
			},
		})
	}
	locks, note := CapList(answer.Locks, MaxLocks)
	if note != "" {
		result.Notes = append(result.Notes, note)
	}
	labels := newLabelOfRunCache(t.deps.Labels)
	for _, lock := range locks {
		result.Rows = append(result.Rows, Row{
			Label:   labels.of(ctx, lock.RunID),
			Handles: []string{RunHandle(lock.RunID)},
			Fields:  map[string]any{"resource": lock.Resource, "run_id": lock.RunID},
		})
	}
	return result, StatusOK, nil
}

// listFreezesTool lists the active freezes and the most recent ended ones.
type listFreezesTool struct{ deps Deps }

func (listFreezesTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "list_freezes",
		Description: "List the active environment freezes and the recently ended ones, with their reasons and windows.",
		Schema:      json.RawMessage(noArgumentsSchema),
	}
}

type freezesAnswer struct {
	Active []freezeAnswerItem `json:"active"`
	Ended  []freezeAnswerItem `json:"ended"`
}

type freezeAnswerItem struct {
	Environment   string   `json:"environment"`
	Jobs          []string `json:"jobs"`
	Reason        string   `json:"reason"`
	CreatedByName string   `json:"created_by_name"`
	CreatedAt     string   `json:"created_at"`
	ExpiresAt     string   `json:"expires_at"`
	EndedAt       *string  `json:"ended_at"`
	Active        bool     `json:"active"`
}

func (t listFreezesTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	if err := decodeNoArguments(args); err != nil {
		return Result{Notes: []string{"bad arguments: " + err.Error()}}, StatusError, nil
	}
	var answer freezesAnswer
	if err := t.deps.API.Get(ctx, "/api/v1/freezes", nil, &answer); err != nil {
		return approvalFailure(ctx, err)
	}
	var result Result
	for _, freeze := range answer.Active {
		result.Rows = append(result.Rows, t.freezeRow(ctx, freeze))
	}
	ended, note := CapList(answer.Ended, MaxEndedFreezes)
	if note != "" {
		result.Notes = append(result.Notes, note)
	}
	for _, freeze := range ended {
		result.Rows = append(result.Rows, t.freezeRow(ctx, freeze))
	}
	return result, StatusOK, nil
}

func (t listFreezesTool) freezeRow(ctx context.Context, freeze freezeAnswerItem) Row {
	label, err := t.deps.Labels.LabelOf(ctx, freeze.Environment)
	if err != nil || label == "" {
		label = UnknownLabel
	}
	jobs := freeze.Jobs
	if jobs == nil {
		jobs = []string{}
	}
	return Row{
		Label: label,
		Fields: map[string]any{
			"environment": freeze.Environment, "jobs": jobs, "reason": Clip(freeze.Reason, MaxDetailChars),
			"created_by_name": freeze.CreatedByName, "created_at": freeze.CreatedAt, "expires_at": freeze.ExpiresAt,
			"active": freeze.Active, "ended_at": freeze.EndedAt,
		},
	}
}
