package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

// invSourceChars caps the text of a service's file in get_service.
const invSourceChars = 6000

// inventoryTools returns get_inventory, get_service and get_audit.
func inventoryTools(d Deps) []Tool {
	return []Tool{
		invGetInventory{api: d.API},
		invGetService{api: d.API},
		invGetAudit{api: d.API},
	}
}

type invGetInventory struct{ api APIClient }

func (invGetInventory) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_inventory",
		Description: "Read the environments, services and last sync state of the inventory.",
		Schema:      json.RawMessage(`{"type":"object","properties":{},"required":[],"additionalProperties":false}`),
	}
}

func (t invGetInventory) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in struct{}
	if err := invDecodeArgs(args, &in); err != nil {
		return invBadArguments(err), StatusError, nil
	}
	var answer map[string]any
	if err := t.api.Get(ctx, "/api/v1/inventory", nil, &answer); err != nil {
		return invAPIFailure(ctx, err)
	}
	return invInventoryResult(answer), StatusOK, nil
}

type invGetService struct{ api APIClient }

func (invGetService) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_service",
		Description: "Read one service: its inventory definition and, per environment, what runs there with its deployments and config.",
		Schema: json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","minLength":1}},` +
			`"required":["name"],"additionalProperties":false}`),
	}
}

func (t invGetService) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := invDecodeArgs(args, &in); err != nil {
		return invBadArguments(err), StatusError, nil
	}
	if in.Name == "" {
		return invBadArguments(errors.New("name is required")), StatusError, nil
	}
	escaped := url.PathEscape(in.Name)

	var result Result
	var block map[string]any
	if err := t.api.Get(ctx, "/api/v1/inventory/services/"+escaped, nil, &block); err != nil {
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 403 {
			return invAPIFailure(ctx, err)
		}
		result.Notes = append(result.Notes, "inventory block not available: needs view_inventory")
	} else {
		fields := Pick(block, "name", "file", "versions", "environments", "line", "source")
		fields["source"] = Clip(invString(block["source"]), invSourceChars)
		result.Rows = append(result.Rows, Row{Fields: fields})
	}

	var page map[string]any
	if err := t.api.Get(ctx, "/api/v1/services/"+escaped, nil, &page); err != nil {
		return invAPIFailure(ctx, err)
	}
	deployments := invMaps(page["deployments"])
	configs := invMaps(page["config"])
	for _, env := range invMaps(page["environments"]) {
		name := invString(env["environment"])
		fields := map[string]any{
			"environment": name,
			"cell":        env["cell"],
			"deployments": invDeployments(deployments, name),
			"config":      invConfigs(configs, name),
		}
		result.Rows = append(result.Rows, Row{Label: invString(env["label"]), Fields: fields})
	}
	return result, StatusOK, nil
}

type invGetAudit struct{ api APIClient }

func (invGetAudit) Def() provider.ToolDef {
	return provider.ToolDef{
		Name:        "get_audit",
		Description: "Read entries of the audit log, newest first, filtered by actor, action, target, time and paging.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"actor":{"type":"string"},"action":{"type":"string"},"target_type":{"type":"string"},` +
			`"target_id":{"type":"string"},"since":{"type":"string"},` +
			`"before":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1,"maximum":50}},` +
			`"required":[],"additionalProperties":false}`),
	}
}

func (t invGetAudit) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in struct {
		Actor      string `json:"actor"`
		Action     string `json:"action"`
		TargetType string `json:"target_type"`
		TargetID   string `json:"target_id"`
		Since      string `json:"since"`
		Before     *int64 `json:"before"`
		Limit      *int   `json:"limit"`
	}
	if err := invDecodeArgs(args, &in); err != nil {
		return invBadArguments(err), StatusError, nil
	}
	if in.Before != nil && *in.Before < 0 {
		return invBadArguments(errors.New("before must not be negative")), StatusError, nil
	}
	if in.Limit != nil && (*in.Limit < 1 || *in.Limit > 50) {
		return invBadArguments(errors.New("limit must be between 1 and 50")), StatusError, nil
	}
	query := url.Values{}
	for key, value := range map[string]string{
		"actor": in.Actor, "action": in.Action, "target_type": in.TargetType,
		"target_id": in.TargetID, "since": in.Since,
	} {
		if value != "" {
			query.Set(key, value)
		}
	}
	if in.Before != nil {
		query.Set("before", strconv.FormatInt(*in.Before, 10))
	}
	if in.Limit != nil {
		query.Set("limit", strconv.Itoa(*in.Limit))
	}

	var answer map[string]any
	if err := t.api.Get(ctx, "/api/v1/admin/audit", query, &answer); err != nil {
		return invAPIFailure(ctx, err)
	}
	var result Result
	for _, entry := range invMaps(answer["entries"]) {
		id, _ := entry["id"].(float64)
		detail, err := json.Marshal(entry["detail"])
		if err != nil {
			return Result{}, StatusError, fmt.Errorf("encode audit detail: %w", err)
		}
		fields := Pick(entry, "id", "at", "actor", "action", "target_type", "target_id")
		fields["detail"] = Clip(string(detail), MaxDetailChars)
		if entry["detail"] == nil {
			fields["detail"] = ""
		}
		result.Rows = append(result.Rows, Row{Handles: []string{AuditHandle(int64(id))}, Fields: fields})
	}
	return result, StatusOK, nil
}

// invInventoryResult shapes the inventory answer: the sync row, one row per environment, one per service.
func invInventoryResult(answer map[string]any) Result {
	var result Result
	sync := map[string]any{"sync_error": answer["sync_error"], "sync_error_at": answer["sync_error_at"], "rejected": nil}
	if rejected, ok := answer["rejected"].(map[string]any); ok {
		problems, note := CapList(invMaps(rejected["problems"]), MaxProblems)
		if note != "" {
			result.Notes = append(result.Notes, note)
		}
		picked := make([]map[string]any, 0, len(problems))
		for _, problem := range problems {
			picked = append(picked, Pick(problem, "file", "line", "message"))
		}
		sync["rejected"] = map[string]any{"commit": rejected["commit"], "problems": picked}
	}
	result.Rows = append(result.Rows, Row{Fields: sync})

	if invReduced(answer) {
		result.Notes = append(result.Notes, "reduced inventory: needs view_inventory")
	}
	for _, env := range invMaps(answer["environments"]) {
		result.Rows = append(result.Rows, Row{Label: invString(env["label"]), Fields: Pick(env, "name", "label", "aws_account")})
	}
	services, note := CapList(invMaps(answer["services"]), MaxListRows)
	if note != "" {
		result.Notes = append(result.Notes, note)
	}
	for _, service := range services {
		result.Rows = append(result.Rows, Row{Fields: Pick(service, "name")})
	}
	return result
}

// invReduced says the answer is the reduced form given without view_inventory: no services and no sync state.
func invReduced(answer map[string]any) bool {
	return len(invMaps(answer["services"])) == 0 &&
		answer["checked_at"] == nil && answer["activated_at"] == nil && answer["sync_error_at"] == nil &&
		invString(answer["sync_error"]) == "" && answer["rejected"] == nil
}

func invDeployments(deployments []map[string]any, environment string) []map[string]any {
	out := make([]map[string]any, 0)
	for _, deployment := range deployments {
		if invString(deployment["environment"]) == environment {
			out = append(out, Pick(deployment, "run_id", "leg_id", "version", "state", "at", "by"))
		}
	}
	return out
}

func invConfigs(configs []map[string]any, environment string) []map[string]any {
	out := make([]map[string]any, 0)
	for _, change := range configs {
		if invString(change["environment"]) != environment {
			continue
		}
		items := make([]map[string]any, 0)
		for _, item := range invMaps(change["items"]) {
			items = append(items, Pick(item, "kind", "name", "destination", "checksum"))
		}
		out = append(out, map[string]any{"run_id": change["run_id"], "at": change["at"], "items": items})
	}
	return out
}

// invMaps returns the objects of a JSON array; anything else is an empty list.
func invMaps(value any) []map[string]any {
	items, _ := value.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if object, ok := item.(map[string]any); ok {
			out = append(out, object)
		}
	}
	return out
}

func invString(value any) string {
	text, _ := value.(string)
	return text
}

// invDecodeArgs decodes the arguments, refusing unknown fields. No arguments are an empty object.
func invDecodeArgs(args json.RawMessage, into any) error {
	if len(args) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

func invBadArguments(err error) Result {
	return Result{Notes: []string{"bad arguments: " + err.Error()}}
}

// invAPIFailure maps an API error to the status of a tool result; only a cancelled context is a Go error.
func invAPIFailure(ctx context.Context, err error) (Result, Status, error) {
	if ctx.Err() != nil {
		return Result{}, StatusError, ctx.Err()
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
	default:
		return Result{Notes: []string{fmt.Sprintf("the API answered %d", apiErr.Status)}}, StatusError, nil
	}
}
