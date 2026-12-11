package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

// diffTools returns diff_runs, which reads each run through get_run and get_plan and compares the results.
func diffTools(d Deps) []Tool { return []Tool{diffRunsTool{deps: d}} }

type diffRunsTool struct{ deps Deps }

const diffRunsSchema = `{"type":"object","properties":{"a":{"type":"integer","minimum":1},"b":{"type":"integer","minimum":1}},"required":["a","b"],"additionalProperties":false}`

type diffRunsArgs struct {
	A int64 `json:"a"`
	B int64 `json:"b"`
}

// diffRunSnapshot is one run as get_run and get_plan shaped it.
type diffRunSnapshot struct {
	id       int64
	label    string
	header   map[string]any
	services []diffService
	changes  []diffConfigChange
}

type diffService struct {
	name, version, imageDigest string
}

type diffConfigChange struct {
	service, file, key, change string
}

func (diffRunsTool) Def() provider.ToolDef {
	return provider.ToolDef{Name: "diff_runs", Description: "Compare two runs: their services' versions and images, and the configuration keys their plans change.", Schema: json.RawMessage(diffRunsSchema)}
}

func (t diffRunsTool) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in diffRunsArgs
	if err := runsDecode(args, &in); err != nil {
		return runsBadArguments(err)
	}
	if err := runsCheckRunID(in.A); err != nil {
		return runsBadArguments(err)
	}
	if err := runsCheckRunID(in.B); err != nil {
		return runsBadArguments(err)
	}
	a, failed, status, err := t.readRun(ctx, in.A)
	if failed != nil || err != nil {
		return *failed, status, err
	}
	b, failed, status, err := t.readRun(ctx, in.B)
	if failed != nil || err != nil {
		return *failed, status, err
	}
	return diffRunSnapshots(a, b), StatusOK, nil
}

// readRun reads a run and its plan through the get_run and get_plan tools; a failed read returns its result.
func (t diffRunsTool) readRun(ctx context.Context, id int64) (diffRunSnapshot, *Result, Status, error) {
	args, err := json.Marshal(runsGetArgs{RunID: id})
	if err != nil {
		return diffRunSnapshot{}, nil, StatusError, err
	}
	get, status, err := runsGetTool(t).Run(ctx, args)
	if err != nil || status != StatusOK {
		return diffRunSnapshot{}, diffNamed(id, get), status, err
	}
	plan, status, err := runsPlanTool(t).Run(ctx, args)
	if err != nil || status != StatusOK {
		return diffRunSnapshot{}, diffNamed(id, plan), status, err
	}
	snapshot := diffRunSnapshot{id: id, label: get.Rows[0].Label, header: get.Rows[0].Fields}
	for _, row := range plan.Rows {
		if _, isService := row.Fields["image_digest"]; isService {
			snapshot.services = append(snapshot.services, diffService{
				name:        row.Fields["name"].(string),
				version:     row.Fields["version"].(string),
				imageDigest: row.Fields["image_digest"].(string),
			})
		}
		if _, isChange := row.Fields["change"]; isChange {
			snapshot.changes = append(snapshot.changes, diffConfigChange{
				service: row.Fields["service"].(string),
				file:    row.Fields["file"].(string),
				key:     row.Fields["key"].(string),
				change:  row.Fields["change"].(string),
			})
		}
	}
	return snapshot, nil, StatusOK, nil
}

// diffNamed puts the run's id in front of each note of a failed read.
func diffNamed(id int64, failed Result) *Result {
	named := Result{Notes: make([]string, 0, len(failed.Notes))}
	for _, note := range failed.Notes {
		named.Notes = append(named.Notes, fmt.Sprintf("run %d: %s", id, note))
	}
	return &named
}

func diffRunSnapshots(a, b diffRunSnapshot) Result {
	var res Result
	headerFields := map[string]any{"a": diffHeader(a), "b": diffHeader(b)}
	res.Rows = append(res.Rows, Row{Label: b.label, Handles: []string{RunHandle(a.id), RunHandle(b.id)}, Fields: headerFields})
	res.Rows = append(res.Rows, diffServiceRows(a, b)...)
	res.Rows = append(res.Rows, diffChangeRows(a, b)...)
	if a.label != b.label {
		res.Notes = append(res.Notes, fmt.Sprintf("the runs are in different labels: run %d is %q, run %d is %q; the rows carry run %d's label", a.id, a.label, b.id, b.label, b.id))
	}
	return res
}

func diffHeader(run diffRunSnapshot) map[string]any {
	return map[string]any{
		"job":         run.header["job_id"],
		"environment": run.header["environment"],
		"label":       run.header["label"],
		"state":       run.header["state"],
	}
}

// diffServiceRows gives one row per service whose version or image differs; a service missing from a run counts as empty.
func diffServiceRows(a, b diffRunSnapshot) []Row {
	aServices := diffServicesByName(a.services)
	bServices := diffServicesByName(b.services)
	var rows []Row
	for _, name := range diffUnionNames(a.services, b.services) {
		aService, bService := aServices[name], bServices[name]
		if aService.version == bService.version && aService.imageDigest == bService.imageDigest {
			continue
		}
		rows = append(rows, Row{Label: b.label, Handles: []string{}, Fields: map[string]any{
			"service": name,
			"a":       map[string]any{"version": aService.version, "image_digest": aService.imageDigest},
			"b":       map[string]any{"version": bService.version, "image_digest": bService.imageDigest},
		}})
	}
	return rows
}

// diffChangeRows gives one row per configuration key whose change kind differs between the two plans.
func diffChangeRows(a, b diffRunSnapshot) []Row {
	aChanges := map[diffChangeKey]string{}
	for _, change := range a.changes {
		aChanges[diffChangeKeyOf(change)] = change.change
	}
	bChanges := map[diffChangeKey]string{}
	for _, change := range b.changes {
		bChanges[diffChangeKeyOf(change)] = change.change
	}
	var rows []Row
	for _, change := range diffUnionChanges(a.changes, b.changes) {
		key := diffChangeKeyOf(change)
		aKind, bKind := aChanges[key], bChanges[key]
		if aKind == bKind {
			continue
		}
		var handles []string
		if aKind != "" {
			handles = append(handles, ConfigHandle(a.id, key.service, key.file, key.key))
		}
		if bKind != "" {
			handles = append(handles, ConfigHandle(b.id, key.service, key.file, key.key))
		}
		rows = append(rows, Row{Label: b.label, Handles: handles, Fields: map[string]any{
			"service": key.service,
			"file":    key.file,
			"key":     key.key,
			"a":       aKind,
			"b":       bKind,
		}})
	}
	return rows
}

type diffChangeKey struct {
	service, file, key string
}

func diffChangeKeyOf(change diffConfigChange) diffChangeKey {
	return diffChangeKey{service: change.service, file: change.file, key: change.key}
}

func diffServicesByName(services []diffService) map[string]diffService {
	byName := make(map[string]diffService, len(services))
	for _, service := range services {
		byName[service.name] = service
	}
	return byName
}

// diffUnionNames lists the service names of a then of b, each once, in that order.
func diffUnionNames(a, b []diffService) []string {
	seen := map[string]bool{}
	var names []string
	for _, service := range append(append([]diffService{}, a...), b...) {
		if !seen[service.name] {
			seen[service.name] = true
			names = append(names, service.name)
		}
	}
	return names
}

// diffUnionChanges lists the configuration keys of a then of b, each once, in that order.
func diffUnionChanges(a, b []diffConfigChange) []diffConfigChange {
	seen := map[diffChangeKey]bool{}
	var keys []diffConfigChange
	for _, change := range append(append([]diffConfigChange{}, a...), b...) {
		key := diffChangeKeyOf(change)
		if !seen[key] {
			seen[key] = true
			keys = append(keys, change)
		}
	}
	return keys
}
