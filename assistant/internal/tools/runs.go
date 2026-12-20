package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

const runsMaxListLimit = 50

// runTools returns the run tools: the list, one run, its log and its plan.
func runTools(d Deps) []Tool {
	return []Tool{
		runsListTool{deps: d},
		runsGetTool{deps: d},
		runsLogTool{deps: d},
		runsPlanTool{deps: d},
	}
}

type runsListTool struct{ deps Deps }

type runsGetTool struct{ deps Deps }

type runsLogTool struct{ deps Deps }

type runsPlanTool struct{ deps Deps }

const runsListSchema = `{"type":"object","properties":{"job":{"type":"string"},"environment":{"type":"string"},"label":{"type":"string"},"service":{"type":"string"},"since":{"type":"string"},"state":{"type":"array","description":"Run states to include. partially_succeeded means some steps failed: it counts as a failed run, so ask for failed and partially_succeeded together.","items":{"type":"string","enum":["resolving","planned","waiting_approval","queued","running","cancelling","needs_reconciliation","succeeded","partially_succeeded","failed","cancelled","rejected","expired","invalidated"]}},"q":{"type":"string"},"before":{"type":"integer","minimum":1},"limit":{"type":"integer","minimum":1,"maximum":50}},"required":[],"additionalProperties":false}`

const runsGetSchema = `{"type":"object","properties":{"run_id":{"type":"integer","minimum":1}},"required":["run_id"],"additionalProperties":false}`

const runsLogSchema = `{"type":"object","properties":{"run_id":{"type":"integer","minimum":1},"service":{"type":"string"},"step":{"type":"string"},"level":{"type":"string"},"q":{"type":"string"},"after":{"type":"string"},"limit":{"type":"integer","minimum":1,"maximum":120}},"required":["run_id"],"additionalProperties":false}`

func (runsListTool) Def() provider.ToolDef {
	return provider.ToolDef{Name: "list_runs", Description: "List runs, newest first, filtered by job, environment, label, service, start date, state or a text search.", Schema: json.RawMessage(runsListSchema)}
}

func (runsGetTool) Def() provider.ToolDef {
	return provider.ToolDef{Name: "get_run", Description: "Read one run with its steps, failures, approval and inputs.", Schema: json.RawMessage(runsGetSchema)}
}

func (runsLogTool) Def() provider.ToolDef {
	return provider.ToolDef{Name: "get_run_log", Description: "Read log lines of one run, filtered by service, step, level or text, one page at a time.", Schema: json.RawMessage(runsLogSchema)}
}

func (runsPlanTool) Def() provider.ToolDef {
	return provider.ToolDef{Name: "get_plan", Description: "Read the plan of one run: its services, configuration key changes, checks and the runs it required.", Schema: json.RawMessage(runsGetSchema)}
}

type runsListArgs struct {
	Job         string   `json:"job"`
	Environment string   `json:"environment"`
	Label       string   `json:"label"`
	Service     string   `json:"service"`
	Since       string   `json:"since"`
	State       []string `json:"state"`
	Query       string   `json:"q"`
	Before      *int64   `json:"before"`
	Limit       *int64   `json:"limit"`
}

type runsGetArgs struct {
	RunID int64 `json:"run_id"`
}

type runsLogArgs struct {
	RunID   int64  `json:"run_id"`
	Service string `json:"service"`
	Step    string `json:"step"`
	Level   string `json:"level"`
	Query   string `json:"q"`
	After   string `json:"after"`
	Limit   *int64 `json:"limit"`
}

// The wire types below mirror the JSON of the orchestrator's run and plan answers.

type runsListWire struct {
	Runs       []runsRunWire `json:"runs"`
	NextBefore *int64        `json:"next_before"`
}

type runsRunWire struct {
	ID              int64           `json:"id"`
	JobID           string          `json:"job_id"`
	Environment     string          `json:"environment"`
	Label           string          `json:"label"`
	State           string          `json:"state"`
	WaitReason      string          `json:"wait_reason"`
	EndReason       string          `json:"end_reason"`
	RequestedByName string          `json:"requested_by_name"`
	Via             string          `json:"via"`
	CreatedAt       time.Time       `json:"created_at"`
	FinishedAt      *time.Time      `json:"finished_at"`
	Summary         runsSummaryWire `json:"summary"`
}

type runsSummaryWire struct {
	Failures []runsFailureWire `json:"failures"`
}

type runsFailureWire struct {
	LegID   int64  `json:"leg_id"`
	Service string `json:"service"`
	Step    string `json:"step"`
	Detail  string `json:"detail"`
}

type runsDetailWire struct {
	runsRunWire
	ManifestID       string            `json:"manifest_id"`
	ApprovalRequired bool              `json:"approval_required"`
	Approval         *runsApprovalWire `json:"approval"`
	Inputs           []runsInputWire   `json:"inputs"`
	Steps            []runsStepWire    `json:"steps"`
	Legs             []runsLegWire     `json:"legs"`
}

type runsApprovalWire struct {
	Decision    string    `json:"decision"`
	Comment     string    `json:"comment"`
	RequestedAt time.Time `json:"requested_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

type runsInputWire struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type runsStepWire struct {
	Name string `json:"name"`
	Use  string `json:"use"`
}

type runsLegWire struct {
	Step  string `json:"step"`
	State string `json:"state"`
}

type runsLogWire struct {
	Lines []runsLineWire `json:"lines"`
	Next  string         `json:"next"`
	Gaps  []runsGapWire  `json:"gaps"`
}

type runsLineWire struct {
	LegID int64     `json:"leg_id"`
	Seq   int64     `json:"seq"`
	At    time.Time `json:"at"`
	Level string    `json:"level"`
	Text  string    `json:"text"`
}

type runsGapWire struct {
	LegID   int64  `json:"leg_id"`
	FromSeq int64  `json:"from_seq"`
	ToSeq   int64  `json:"to_seq"`
	Note    string `json:"note"`
}

type runsPlanWire struct {
	Label       string                `json:"label"`
	Services    []runsPlanServiceWire `json:"services"`
	Checks      []runsPlanCheckWire   `json:"checks"`
	RequiresMet []runsRequiresWire    `json:"requires_met"`
}

type runsPlanServiceWire struct {
	Name            string               `json:"name"`
	Group           string               `json:"group"`
	Version         string               `json:"version"`
	PreviousVersion string               `json:"previous_version"`
	ImageDigest     string               `json:"image_digest"`
	Config          []runsPlanConfigWire `json:"config"`
}

type runsPlanConfigWire struct {
	Name string            `json:"name"`
	Keys *runsPlanKeysWire `json:"keys"`
}

type runsPlanKeysWire struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
}

type runsPlanCheckWire struct {
	Name    string `json:"name"`
	Service string `json:"service"`
	Status  string `json:"status"`
	Detail  string `json:"detail"`
}

type runsRequiresWire struct {
	RunID       int64     `json:"run_id"`
	Job         string    `json:"job"`
	Environment string    `json:"environment"`
	FinishedAt  time.Time `json:"finished_at"`
}

func (t runsListTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in runsListArgs
	if err := runsDecode(args, &in); err != nil {
		return runsBadArguments(err)
	}
	if in.Before != nil && *in.Before < 1 {
		return runsBadArguments(errors.New("before must be a positive run id"))
	}
	if in.Limit != nil && (*in.Limit < 1 || *in.Limit > runsMaxListLimit) {
		return runsBadArguments(fmt.Errorf("limit must be between 1 and %d", runsMaxListLimit))
	}
	query := url.Values{}
	runsSetIfSet(query, "job", in.Job)
	runsSetIfSet(query, "environment", in.Environment)
	runsSetIfSet(query, "label", in.Label)
	runsSetIfSet(query, "service", in.Service)
	runsSetIfSet(query, "since", in.Since)
	runsSetIfSet(query, "q", in.Query)
	states, includedPartial := runsStatesWithPartial(in.State)
	for _, state := range states {
		query.Add("state", state)
	}
	if in.Before != nil {
		query.Set("before", strconv.FormatInt(*in.Before, 10))
	}
	if in.Limit != nil {
		query.Set("limit", strconv.FormatInt(*in.Limit, 10))
	}
	var page runsListWire
	if err := t.deps.API.Get(ctx, "/api/v1/runs", query, &page); err != nil {
		return runsFailure(ctx, err)
	}
	var res Result
	for _, run := range page.Runs {
		failures := runsCapFailures(&res, run.Summary.Failures)
		res.Rows = append(res.Rows, Row{
			Label:   run.Label,
			Handles: []string{RunHandle(run.ID)},
			Fields:  runsRunFields(run, failures),
		})
	}
	if includedPartial {
		res.Notes = append(res.Notes, "partially_succeeded runs are failed runs (some steps failed) and are included with the failed ones.")
	}
	if page.NextBefore != nil {
		res.Notes = append(res.Notes, fmt.Sprintf("next_before: %d", *page.NextBefore))
	}
	return res, StatusOK, nil
}

// runsStatesWithPartial adds partially_succeeded when failed is asked for without it, because a partially succeeded
// run is a failed run; the bool says it was added.
func runsStatesWithPartial(states []string) ([]string, bool) {
	if !slices.Contains(states, "failed") || slices.Contains(states, "partially_succeeded") {
		return states, false
	}
	return append(slices.Clone(states), "partially_succeeded"), true
}

func (t runsGetTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in runsGetArgs
	if err := runsDecode(args, &in); err != nil {
		return runsBadArguments(err)
	}
	if err := runsCheckRunID(in.RunID); err != nil {
		return runsBadArguments(err)
	}
	var run runsDetailWire
	if err := t.deps.API.Get(ctx, fmt.Sprintf("/api/v1/runs/%d", in.RunID), nil, &run); err != nil {
		return runsFailure(ctx, err)
	}
	var res Result
	failures := runsCapFailures(&res, run.Summary.Failures)
	steps, note := CapList(run.Steps, MaxSteps)
	if note != "" {
		res.Notes = append(res.Notes, note)
	}
	fields := runsRunFields(run.runsRunWire, failures)
	fields["manifest_id"] = run.ManifestID
	fields["approval_required"] = run.ApprovalRequired
	fields["approval"] = runsApprovalFields(run.Approval)
	fields["inputs"] = runsInputFields(run.Inputs)
	fields["steps"] = runsStepFields(steps, run.Legs)
	res.Rows = []Row{{Label: run.Label, Handles: []string{RunHandle(run.ID)}, Fields: fields}}
	return res, StatusOK, nil
}

func (t runsLogTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in runsLogArgs
	if err := runsDecode(args, &in); err != nil {
		return runsBadArguments(err)
	}
	if err := runsCheckRunID(in.RunID); err != nil {
		return runsBadArguments(err)
	}
	if in.Limit != nil && (*in.Limit < 1 || *in.Limit > MaxLogLines) {
		return runsBadArguments(fmt.Errorf("limit must be between 1 and %d", MaxLogLines))
	}
	query := url.Values{}
	runsSetIfSet(query, "service", in.Service)
	runsSetIfSet(query, "step", in.Step)
	runsSetIfSet(query, "level", in.Level)
	runsSetIfSet(query, "q", in.Query)
	runsSetIfSet(query, "after", in.After)
	if in.Limit != nil {
		query.Set("limit", strconv.FormatInt(*in.Limit, 10))
	}
	var page runsLogWire
	if err := t.deps.API.Get(ctx, fmt.Sprintf("/api/v1/runs/%d/log", in.RunID), query, &page); err != nil {
		return runsFailure(ctx, err)
	}
	label, err := t.deps.Labels.LabelOfRun(ctx, in.RunID)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, StatusError, ctx.Err()
		}
		label = UnknownLabel
	}
	var res Result
	lines, note := CapList(page.Lines, MaxLogLines)
	if note != "" {
		res.Notes = append(res.Notes, note)
	}
	for _, line := range lines {
		res.Rows = append(res.Rows, Row{
			Label:   label,
			Handles: []string{LogHandle(in.RunID, line.LegID, line.Seq)},
			Fields: map[string]any{
				"leg_id": line.LegID,
				"seq":    line.Seq,
				"at":     line.At,
				"level":  line.Level,
				"text":   Clip(line.Text, MaxDetailChars),
			},
		})
	}
	for _, gap := range page.Gaps {
		gapNote := fmt.Sprintf("leg %d: lines %d to %d missing", gap.LegID, gap.FromSeq, gap.ToSeq)
		if gap.Note != "" {
			gapNote += " (" + gap.Note + ")"
		}
		res.Notes = append(res.Notes, gapNote)
	}
	if page.Next != "" {
		res.Notes = append(res.Notes, "next: "+page.Next)
	}
	return res, StatusOK, nil
}

func (t runsPlanTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in runsGetArgs
	if err := runsDecode(args, &in); err != nil {
		return runsBadArguments(err)
	}
	if err := runsCheckRunID(in.RunID); err != nil {
		return runsBadArguments(err)
	}
	var plan runsPlanWire
	if err := t.deps.API.Get(ctx, fmt.Sprintf("/api/v1/runs/%d/plan", in.RunID), nil, &plan); err != nil {
		return runsFailure(ctx, err)
	}
	var res Result
	label := plan.Label
	for _, service := range plan.Services {
		res.Rows = append(res.Rows, Row{Label: label, Handles: []string{}, Fields: map[string]any{
			"name":             service.Name,
			"group":            service.Group,
			"version":          service.Version,
			"previous_version": service.PreviousVersion,
			"image_digest":     service.ImageDigest,
		}})
		for _, config := range service.Config {
			if config.Keys == nil {
				continue
			}
			changes := []struct {
				kind string
				keys []string
			}{{"added", config.Keys.Added}, {"removed", config.Keys.Removed}, {"changed", config.Keys.Changed}}
			for _, change := range changes {
				for _, key := range change.keys {
					res.Rows = append(res.Rows, Row{
						Label:   label,
						Handles: []string{ConfigHandle(in.RunID, service.Name, config.Name, key)},
						Fields: map[string]any{
							"service": service.Name,
							"file":    config.Name,
							"key":     key,
							"change":  change.kind,
						},
					})
				}
			}
		}
	}
	for _, check := range plan.Checks {
		res.Rows = append(res.Rows, Row{Label: label, Handles: []string{}, Fields: map[string]any{
			"name":    check.Name,
			"service": check.Service,
			"status":  check.Status,
			"detail":  Clip(check.Detail, MaxDetailChars),
		}})
	}
	for _, required := range plan.RequiresMet {
		res.Rows = append(res.Rows, Row{Label: label, Handles: []string{}, Fields: map[string]any{
			"run_id":      required.RunID,
			"job":         required.Job,
			"environment": required.Environment,
			"finished_at": required.FinishedAt,
		}})
	}
	return res, StatusOK, nil
}

// runsCapFailures keeps the first MaxFailures failures of a run and appends the cap's note to res.
func runsCapFailures(res *Result, failures []runsFailureWire) []runsFailureWire {
	kept, note := CapList(failures, MaxFailures)
	if note != "" {
		res.Notes = append(res.Notes, note)
	}
	return kept
}

func runsRunFields(run runsRunWire, failures []runsFailureWire) map[string]any {
	shaped := make([]map[string]any, 0, len(failures))
	for _, failure := range failures {
		shaped = append(shaped, map[string]any{
			"leg_id":  failure.LegID,
			"service": failure.Service,
			"step":    failure.Step,
			"detail":  Clip(failure.Detail, MaxDetailChars),
		})
	}
	fields := map[string]any{
		"id":                run.ID,
		"job_id":            run.JobID,
		"environment":       run.Environment,
		"label":             run.Label,
		"state":             run.State,
		"wait_reason":       run.WaitReason,
		"end_reason":        run.EndReason,
		"requested_by_name": run.RequestedByName,
		"via":               run.Via,
		"created_at":        run.CreatedAt,
		"finished_at":       run.FinishedAt,
		"failures":          shaped,
	}
	if run.State == "partially_succeeded" {
		fields["outcome"] = "failed (partially succeeded: some steps failed)"
	}
	return fields
}

func runsApprovalFields(approval *runsApprovalWire) map[string]any {
	if approval == nil {
		return nil
	}
	return map[string]any{
		"decision":     approval.Decision,
		"comment":      approval.Comment,
		"requested_at": approval.RequestedAt,
		"expires_at":   approval.ExpiresAt,
	}
}

func runsInputFields(inputs []runsInputWire) []map[string]any {
	shaped := make([]map[string]any, 0, len(inputs))
	for _, input := range inputs {
		shaped = append(shaped, map[string]any{"name": input.Name, "value": input.Value})
	}
	return shaped
}

// runsStepFields gives each step its name, use and the count of its legs per state.
func runsStepFields(steps []runsStepWire, legs []runsLegWire) []map[string]any {
	stateCounts := map[string]map[string]int{}
	for _, leg := range legs {
		if stateCounts[leg.Step] == nil {
			stateCounts[leg.Step] = map[string]int{}
		}
		stateCounts[leg.Step][leg.State]++
	}
	shaped := make([]map[string]any, 0, len(steps))
	for _, step := range steps {
		counts := stateCounts[step.Name]
		if counts == nil {
			counts = map[string]int{}
		}
		shaped = append(shaped, map[string]any{"name": step.Name, "use": step.Use, "legs": counts})
	}
	return shaped
}

func runsCheckRunID(id int64) error {
	if id < 1 {
		return errors.New("run_id must be a positive integer")
	}
	return nil
}

func runsSetIfSet(query url.Values, key, value string) {
	if value != "" {
		query.Set(key, value)
	}
}

// runsDecode reads the arguments; unknown fields are refused and empty arguments count as none.
func runsDecode(args json.RawMessage, into any) error {
	if len(bytes.TrimSpace(args)) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

func runsBadArguments(err error) (Result, Status, error) {
	return Result{Notes: []string{"bad arguments: " + err.Error()}}, StatusError, nil
}

// runsFailure maps a failed read to the tool's answer; a Go error comes back only for a cancelled context.
func runsFailure(ctx context.Context, err error) (Result, Status, error) {
	if ctx.Err() != nil {
		return Result{}, StatusError, ctx.Err()
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return Result{Notes: []string{"the API could not be read"}}, StatusError, nil
	}
	switch {
	case apiErr.Status == 403 && apiErr.Code == "data_policy":
		return Result{Notes: []string{apiErr.Message}}, StatusPolicy, nil
	case apiErr.Status == 403:
		return Result{Notes: []string{"403 from the API: " + apiErr.Message}}, StatusDenied, nil
	case apiErr.Status == 404:
		return Result{Notes: []string{"not found"}}, StatusError, nil
	default:
		return Result{Notes: []string{fmt.Sprintf("the API answered %d", apiErr.Status)}}, StatusError, nil
	}
}
