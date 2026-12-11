package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

// jobSourceChars caps the last good source text of a job.
const jobSourceChars = 6000

var (
	jobsEmptySchema    = json.RawMessage(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`)
	jobsIDSchema       = json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer","minimum":1,"description":"the job's id, as list_jobs gives it"}},"required":["id"],"additionalProperties":false}`)
	jobsVersionsSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer","minimum":1,"description":"the job's id, as list_jobs gives it"},"environment":{"type":"string","minLength":1,"description":"the environment name"}},"required":["id","environment"],"additionalProperties":false}`)
)

// jobTools is the jobs group: the person, the jobs and their definitions, versions and triggers.
func jobTools(d Deps) []Tool {
	return []Tool{
		whoamiTool{api: d.API},
		listJobsTool{api: d.API},
		getJobTool{api: d.API},
		getJobVersionsTool{api: d.API, labels: d.Labels},
		getJobTriggersTool{api: d.API},
	}
}

type grantRecord struct {
	Action      string `json:"action"`
	Label       string `json:"label"`
	Environment string `json:"environment"`
	FolderID    int64  `json:"folder_id"`
}

type whoamiRecord struct {
	Email  string        `json:"email"`
	Name   string        `json:"name"`
	Admin  bool          `json:"admin"`
	Grants []grantRecord `json:"grants"`
}

type whoamiTool struct{ api APIClient }

func (t whoamiTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "whoami",
		Description: "Who the assistant acts for: the person's name, email, admin flag and grants.",
		Schema:      jobsEmptySchema,
	}
}

func (t whoamiTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	if err := jobsDecodeArgs(args, &struct{}{}); err != nil {
		return jobsBadArguments(err)
	}
	var me whoamiRecord
	if err := t.api.Get(ctx, "/api/v1/me", nil, &me); err != nil {
		return jobsAPIFailure(ctx, err)
	}
	grants := make([]map[string]any, 0, len(me.Grants))
	for _, grant := range me.Grants {
		grants = append(grants, map[string]any{
			"action": grant.Action, "label": grant.Label, "environment": grant.Environment, "folder": grant.FolderID,
		})
	}
	fields := map[string]any{"name": me.Name, "email": me.Email, "admin": me.Admin, "grants": grants}
	return Result{Rows: []Row{{Fields: fields}}}, StatusOK, nil
}

type jobRecord struct {
	ID        int64      `json:"id"`
	JobID     string     `json:"job_id"`
	Title     string     `json:"title"`
	Folder    string     `json:"folder"`
	Repo      string     `json:"repo"`
	Path      string     `json:"path"`
	Labels    []string   `json:"labels"`
	SyncedAt  *time.Time `json:"synced_at"`
	CheckedAt *time.Time `json:"checked_at"`
	SyncError string     `json:"sync_error"`
}

type jobListRecord struct {
	Jobs []jobRecord `json:"jobs"`
}

type jobDetailRecord struct {
	jobRecord
	Definition json.RawMessage    `json:"definition"`
	Source     string             `json:"source"`
	Problems   []jobProblemRecord `json:"problems"`
}

type jobProblemRecord struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Message string `json:"message"`
}

type jobDefinitionRecord struct {
	Steps []jobStepRecord `json:"steps"`
}

type jobStepRecord struct {
	Name string `json:"name"`
	Use  string `json:"use"`
}

// jobSummaryFields holds the picks every job row shares.
func jobSummaryFields(job jobRecord) map[string]any {
	return map[string]any{
		"id": job.ID, "job_id": job.JobID, "title": job.Title, "folder": job.Folder,
		"repo": job.Repo, "path": job.Path, "labels": job.Labels,
		"synced_at": job.SyncedAt, "checked_at": job.CheckedAt,
		"sync_error": Clip(job.SyncError, MaxDetailChars),
	}
}

type listJobsTool struct{ api APIClient }

func (t listJobsTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "list_jobs",
		Description: "List the jobs of the repository with their folder, source and sync state.",
		Schema:      jobsEmptySchema,
	}
}

func (t listJobsTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	if err := jobsDecodeArgs(args, &struct{}{}); err != nil {
		return jobsBadArguments(err)
	}
	var list jobListRecord
	if err := t.api.Get(ctx, "/api/v1/jobs", nil, &list); err != nil {
		return jobsAPIFailure(ctx, err)
	}
	rows := make([]Row, 0, len(list.Jobs))
	for _, job := range list.Jobs {
		rows = append(rows, Row{Handles: []string{JobHandle(job.ID)}, Fields: jobSummaryFields(job)})
	}
	return Result{Rows: rows}, StatusOK, nil
}

type getJobTool struct{ api APIClient }

func (t getJobTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_job",
		Description: "Read one job: its parsed definition, last good source text, problems and steps.",
		Schema:      jobsIDSchema,
	}
}

func (t getJobTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var input struct {
		ID *int64 `json:"id"`
	}
	if err := jobsDecodeArgs(args, &input); err != nil {
		return jobsBadArguments(err)
	}
	if err := jobsRequireID(input.ID); err != nil {
		return jobsBadArguments(err)
	}
	var detail jobDetailRecord
	if err := t.api.Get(ctx, fmt.Sprintf("/api/v1/jobs/%d", *input.ID), nil, &detail); err != nil {
		return jobsAPIFailure(ctx, err)
	}
	var notes []string
	problems, problemNote := CapList(detail.Problems, MaxProblems)
	for i := range problems {
		problems[i].Message = Clip(problems[i].Message, MaxDetailChars)
	}
	if problemNote != "" {
		notes = append(notes, problemNote)
	}
	var definition jobDefinitionRecord
	if len(detail.Definition) > 0 {
		if err := json.Unmarshal(detail.Definition, &definition); err != nil {
			return Result{Notes: []string{"the job's definition could not be read"}}, StatusError, nil
		}
	}
	steps, stepNote := CapList(definition.Steps, MaxSteps)
	if stepNote != "" {
		notes = append(notes, stepNote)
	}
	fields := jobSummaryFields(detail.jobRecord)
	fields["definition"] = detail.Definition
	fields["source"] = Clip(detail.Source, jobSourceChars)
	fields["problems"] = append([]jobProblemRecord{}, problems...)
	fields["steps"] = append([]jobStepRecord{}, steps...)
	row := Row{Handles: []string{JobHandle(detail.ID)}, Fields: fields}
	return Result{Rows: []Row{row}, Notes: notes}, StatusOK, nil
}

type versionRecord struct {
	Tag      string          `json:"tag"`
	Digest   string          `json:"digest"`
	PushedAt time.Time       `json:"pushed_at"`
	Requires *requiresRecord `json:"requires,omitempty"`
}

type requiresRecord struct {
	OK     bool   `json:"ok"`
	Reason string `json:"reason"`
}

type groupVersionsRecord struct {
	Services map[string][]versionRecord `json:"services"`
}

type jobVersionsRecord struct {
	Groups map[string]groupVersionsRecord `json:"groups"`
}

type getJobVersionsTool struct {
	api    APIClient
	labels LabelLookup
}

func (t getJobVersionsTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_job_versions",
		Description: "List the newest image versions each service of a job can deploy in one environment, with whether the job's requires rules allow each.",
		Schema:      jobsVersionsSchema,
	}
}

func (t getJobVersionsTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var input struct {
		ID          *int64 `json:"id"`
		Environment string `json:"environment"`
	}
	if err := jobsDecodeArgs(args, &input); err != nil {
		return jobsBadArguments(err)
	}
	if err := jobsRequireID(input.ID); err != nil {
		return jobsBadArguments(err)
	}
	if strings.TrimSpace(input.Environment) == "" {
		return jobsBadArguments(errors.New("environment is required"))
	}
	query := url.Values{"environment": {input.Environment}}
	var listed jobVersionsRecord
	path := fmt.Sprintf("/api/v1/jobs/%d/versions", *input.ID)
	if err := t.api.Get(ctx, path, query, &listed); err != nil {
		return jobsAPIFailure(ctx, err)
	}
	label := jobsLabelOf(ctx, t.labels, input.Environment)
	var rows []Row
	var notes []string
	for _, group := range jobsSortedKeys(listed.Groups) {
		services := listed.Groups[group].Services
		for _, service := range jobsSortedKeys(services) {
			kept, note := CapList(services[service], MaxVersionsPerGroup)
			if note != "" {
				notes = append(notes, note)
			}
			fields := map[string]any{
				"group": group, "service": service, "versions": append([]versionRecord{}, kept...),
			}
			rows = append(rows, Row{Label: label, Fields: fields})
		}
	}
	return Result{Rows: rows, Notes: notes}, StatusOK, nil
}

type triggerRecord struct {
	Name       string        `json:"name"`
	On         string        `json:"on"`
	Label      string        `json:"label"`
	State      string        `json:"state"`
	PollError  string        `json:"poll_error"`
	LastFiring *firingRecord `json:"last_firing"`
}

type firingRecord struct {
	FiredAt time.Time `json:"fired_at"`
}

type triggerListRecord struct {
	Triggers []triggerRecord `json:"triggers"`
}

type getJobTriggersTool struct{ api APIClient }

func (t getJobTriggersTool) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_job_triggers",
		Description: "List a job's triggers with their state, when each last fired and its last poll error.",
		Schema:      jobsIDSchema,
	}
}

func (t getJobTriggersTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var input struct {
		ID *int64 `json:"id"`
	}
	if err := jobsDecodeArgs(args, &input); err != nil {
		return jobsBadArguments(err)
	}
	if err := jobsRequireID(input.ID); err != nil {
		return jobsBadArguments(err)
	}
	var listed triggerListRecord
	if err := t.api.Get(ctx, fmt.Sprintf("/api/v1/jobs/%d/triggers", *input.ID), nil, &listed); err != nil {
		return jobsAPIFailure(ctx, err)
	}
	rows := make([]Row, 0, len(listed.Triggers))
	for _, trigger := range listed.Triggers {
		fields := map[string]any{
			"name": trigger.Name, "on": trigger.On, "state": trigger.State,
			"last_firing": trigger.LastFiring, "poll_error": Clip(trigger.PollError, MaxDetailChars),
		}
		rows = append(rows, Row{Label: trigger.Label, Fields: fields})
	}
	return Result{Rows: rows}, StatusOK, nil
}

// jobsDecodeArgs decodes a tool's arguments, refusing any field the schema does not name.
func jobsDecodeArgs(raw json.RawMessage, into any) error {
	if len(raw) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

func jobsRequireID(id *int64) error {
	switch {
	case id == nil:
		return errors.New("id is required")
	case *id < 1:
		return errors.New("id must be a positive integer")
	}
	return nil
}

func jobsBadArguments(err error) (Result, Status, error) {
	return Result{Notes: []string{"bad arguments: " + err.Error()}}, StatusError, nil
}

// jobsAPIFailure maps a failed API read to a tool outcome; only a cancelled context is a Go error.
func jobsAPIFailure(ctx context.Context, err error) (Result, Status, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Result{}, StatusError, ctxErr
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return Result{Notes: []string{"the API could not be reached"}}, StatusError, nil
	}
	switch {
	case apiErr.Status == 403 && apiErr.Code == "data_policy":
		return Result{Notes: []string{apiErr.Message}}, StatusPolicy, nil
	case apiErr.Status == 403:
		return Result{Notes: []string{"403 from the API: " + apiErr.Message}}, StatusDenied, nil
	case apiErr.Status == 404:
		return Result{Notes: []string{"not found"}}, StatusError, nil
	}
	return Result{Notes: []string{fmt.Sprintf("the API answered %d", apiErr.Status)}}, StatusError, nil
}

// jobsLabelOf resolves an environment's label; an unresolved one gets the strictest policy.
func jobsLabelOf(ctx context.Context, lookup LabelLookup, environment string) string {
	label, err := lookup.LabelOf(ctx, environment)
	if err != nil {
		return UnknownLabel
	}
	return label
}

func jobsSortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
