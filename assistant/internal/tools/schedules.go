package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

// overviewRecentRuns caps the runs that need attention listed by get_overview.
const overviewRecentRuns = 10

// scheduleTools returns the schedule and state reads: schedules, the overview and the running versions.
func scheduleTools(d Deps) []Tool {
	return []Tool{
		listSchedulesTool{deps: d},
		getScheduleTool{deps: d},
		getOverviewTool{deps: d},
		getRunningVersionsTool{deps: d},
	}
}

// The view structs below mirror the JSON of the orchestrator's API.

type scheduleView struct {
	ID          int64           `json:"id"`
	Name        string          `json:"name"`
	JobID       string          `json:"job_id"`
	Environment string          `json:"environment"`
	Label       string          `json:"label"`
	Timezone    string          `json:"timezone"`
	When        string          `json:"when"`
	State       string          `json:"state"`
	PauseReason string          `json:"pause_reason"`
	NextFireAt  *time.Time      `json:"next_fire_at"`
	LastFiring  *scheduleFiring `json:"last_firing"`
}

type scheduleFiring struct {
	Outcome string    `json:"outcome"`
	FiredAt time.Time `json:"fired_at"`
	RunID   *int64    `json:"run_id"`
}

type overviewView struct {
	Runs                      int                   `json:"runs"`
	PrevRuns                  int                   `json:"prev_runs"`
	SuccessRate               *float64              `json:"success_rate"`
	PrevSuccessRate           *float64              `json:"prev_success_rate"`
	MedianDurationSeconds     *int64                `json:"median_duration_seconds"`
	PrevMedianDurationSeconds *int64                `json:"prev_median_duration_seconds"`
	WaitingApproval           int                   `json:"waiting_approval"`
	Attention                 []overviewAttention   `json:"attention"`
	Environments              []overviewEnvironment `json:"environments"`
}

type overviewAttention struct {
	RunID       int64     `json:"run_id"`
	State       string    `json:"state"`
	Job         string    `json:"job"`
	Environment string    `json:"environment"`
	Label       string    `json:"label"`
	Reason      string    `json:"reason"`
	By          string    `json:"by"`
	At          time.Time `json:"at"`
}

type overviewEnvironment struct {
	Environment string     `json:"environment"`
	Label       string     `json:"label"`
	RunID       *int64     `json:"run_id"`
	State       string     `json:"state"`
	Job         string     `json:"job"`
	At          *time.Time `json:"at"`
}

type runningMatrixView struct {
	Environments []struct {
		Name string `json:"name"`
	} `json:"environments"`
	Rows []struct {
		Service string        `json:"service"`
		Cells   []runningCell `json:"cells"`
	} `json:"rows"`
}

type runningCell struct {
	Version string `json:"version"`
	Behind  bool   `json:"behind"`
}

// scheduleFailure maps an API error to a result the model can read; only a cancelled context is a Go error.
func scheduleFailure(ctx context.Context, err error) (Result, Status, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Result{}, StatusError, ctxErr
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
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

// decodeScheduleArguments refuses unknown fields; empty arguments count as none.
func decodeScheduleArguments(args json.RawMessage, into any) error {
	if len(bytes.TrimSpace(args)) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

func badScheduleArguments(err error) (Result, Status, error) {
	return Result{Notes: []string{"bad arguments: " + err.Error()}}, StatusError, nil
}

func scheduleRow(s scheduleView) Row {
	var lastFiring map[string]any
	if s.LastFiring != nil {
		lastFiring = map[string]any{
			"outcome":  s.LastFiring.Outcome,
			"fired_at": s.LastFiring.FiredAt,
			"run_id":   s.LastFiring.RunID,
		}
	}
	return Row{Label: s.Label, Fields: map[string]any{
		"id":           s.ID,
		"name":         Clip(s.Name, MaxDetailChars),
		"job_id":       s.JobID,
		"environment":  s.Environment,
		"when":         Clip(s.When, MaxDetailChars),
		"timezone":     s.Timezone,
		"state":        s.State,
		"pause_reason": Clip(s.PauseReason, MaxDetailChars),
		"next_fire_at": s.NextFireAt,
		"last_firing":  lastFiring,
	}}
}

type listSchedulesTool struct{ deps Deps }

func (listSchedulesTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "list_schedules",
		Description: "List the scheduled runs: name, job, environment, when each fires, whether it is active or paused and why, its next run and its last run's outcome.",
		Schema:      json.RawMessage(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`),
	}
}

func (t listSchedulesTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	if err := decodeScheduleArguments(args, &struct{}{}); err != nil {
		return badScheduleArguments(err)
	}
	var answer struct {
		Schedules []scheduleView `json:"schedules"`
	}
	if err := t.deps.API.Get(ctx, "/api/v1/schedules", url.Values{}, &answer); err != nil {
		return scheduleFailure(ctx, err)
	}
	rows := make([]Row, 0, len(answer.Schedules))
	for _, s := range answer.Schedules {
		rows = append(rows, scheduleRow(s))
	}
	return Result{Rows: rows}, StatusOK, nil
}

type getScheduleTool struct{ deps Deps }

func (getScheduleTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_schedule",
		Description: "Read one scheduled run by its id: the same facts as list_schedules.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer","minimum":1,"description":"The schedule id, from list_schedules."}},"required":["id"],"additionalProperties":false}`),
	}
}

func (t getScheduleTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var input struct {
		ID *int64 `json:"id"`
	}
	if err := decodeScheduleArguments(args, &input); err != nil {
		return badScheduleArguments(err)
	}
	if input.ID == nil || *input.ID < 1 {
		return Result{Notes: []string{"bad arguments: id is required and must be a positive integer"}}, StatusError, nil
	}
	var answer scheduleView
	path := fmt.Sprintf("/api/v1/schedules/%d", *input.ID)
	if err := t.deps.API.Get(ctx, path, url.Values{}, &answer); err != nil {
		return scheduleFailure(ctx, err)
	}
	return Result{Rows: []Row{scheduleRow(answer)}}, StatusOK, nil
}

type getOverviewTool struct{ deps Deps }

func (getOverviewTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_overview",
		Description: "Read the overview of recent runs: run counts and success rates against the previous period, waiting approvals, each environment's latest run and the runs that need attention.",
		Schema:      json.RawMessage(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`),
	}
}

func (t getOverviewTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	if err := decodeScheduleArguments(args, &struct{}{}); err != nil {
		return badScheduleArguments(err)
	}
	var answer overviewView
	if err := t.deps.API.Get(ctx, "/api/v1/analytics/overview", url.Values{}, &answer); err != nil {
		return scheduleFailure(ctx, err)
	}
	totals := Row{Fields: map[string]any{
		"runs":                         answer.Runs,
		"prev_runs":                    answer.PrevRuns,
		"success_rate":                 answer.SuccessRate,
		"prev_success_rate":            answer.PrevSuccessRate,
		"median_duration_seconds":      answer.MedianDurationSeconds,
		"prev_median_duration_seconds": answer.PrevMedianDurationSeconds,
		"waiting_approval":             answer.WaitingApproval,
	}}
	rows := []Row{totals}
	for _, e := range answer.Environments {
		rows = append(rows, Row{Label: e.Label, Fields: map[string]any{
			"environment": e.Environment,
			"label":       e.Label,
			"run_id":      e.RunID,
			"state":       e.State,
			"job":         e.Job,
			"at":          e.At,
		}})
	}
	attention, note := CapList(answer.Attention, overviewRecentRuns)
	var notes []string
	if note != "" {
		notes = append(notes, note)
	}
	for _, a := range attention {
		rows = append(rows, Row{Label: a.Label, Handles: []string{RunHandle(a.RunID)}, Fields: map[string]any{
			"run_id":      a.RunID,
			"state":       a.State,
			"job":         a.Job,
			"environment": a.Environment,
			"label":       a.Label,
			"reason":      Clip(a.Reason, MaxDetailChars),
			"by":          a.By,
			"at":          a.At,
		}})
	}
	return Result{Rows: rows, Notes: notes}, StatusOK, nil
}

type getRunningVersionsTool struct{ deps Deps }

func (getRunningVersionsTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_running_versions",
		Description: "Read the version each service runs in each environment, and whether an environment with the same label runs a newer version.",
		Schema:      json.RawMessage(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`),
	}
}

type runningPlace struct {
	service     string
	environment string
	cell        runningCell
}

func (t getRunningVersionsTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	if err := decodeScheduleArguments(args, &struct{}{}); err != nil {
		return badScheduleArguments(err)
	}
	var matrix runningMatrixView
	if err := t.deps.API.Get(ctx, "/api/v1/versions/running", url.Values{}, &matrix); err != nil {
		return scheduleFailure(ctx, err)
	}
	var places []runningPlace
	for _, row := range matrix.Rows {
		for i, cell := range row.Cells {
			if i >= len(matrix.Environments) {
				break
			}
			places = append(places, runningPlace{service: row.Service, environment: matrix.Environments[i].Name, cell: cell})
		}
	}
	kept, note := CapList(places, MaxListRows)
	var notes []string
	if note != "" {
		notes = append(notes, note)
	}
	rows := make([]Row, 0, len(kept))
	for _, place := range kept {
		label, err := t.deps.Labels.LabelOf(ctx, place.environment)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return Result{}, StatusError, ctxErr
			}
			return Result{Notes: []string{"the label of " + place.environment + " could not be read"}}, StatusError, nil
		}
		rows = append(rows, Row{Label: label, Fields: map[string]any{
			"service":     place.service,
			"environment": place.environment,
			"version":     place.cell.Version,
			"behind":      place.cell.Behind,
		}})
	}
	return Result{Rows: rows, Notes: notes}, StatusOK, nil
}
