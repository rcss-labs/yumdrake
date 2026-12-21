package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

// Bounds of tail_service_logs; the orchestrator enforces the same ones.
const (
	liveMaxMinutes = 60
	liveMaxLines   = 100
	liveMaxMatch   = 200
)

// liveTools returns get_service_health, get_stopped_tasks and tail_service_logs: reads of what runs in AWS right now.
func liveTools(d Deps) []Tool {
	return []Tool{
		liveHealth{api: d.API},
		liveStopped{api: d.API},
		liveLogs{api: d.API},
	}
}

const liveTargetProperties = `"service":{"type":"string","minLength":1},"environment":{"type":"string","minLength":1}`

type liveTarget struct {
	Service     string `json:"service"`
	Environment string `json:"environment"`
}

func (t liveTarget) check() error {
	if t.Service == "" || t.Environment == "" {
		return errors.New("service and environment are required")
	}
	return nil
}

func (t liveTarget) path(kind string) string {
	return "/api/v1/services/" + url.PathEscape(t.Service) + "/live/" + kind
}

type liveHealth struct{ api APIClient }

func (liveHealth) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "get_service_health",
		Description: "Read live from AWS how one service is doing now in one environment: ECS counts, deployments with rollout state and " +
			"reason, circuit breaker, rollback and recent service events, or the Lambda state, aliases and last-hour metrics.",
		Schema: json.RawMessage(`{"type":"object","properties":{` + liveTargetProperties + `},"required":["service","environment"],"additionalProperties":false}`),
	}
}

func (t liveHealth) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in liveTarget
	if err := invDecodeArgs(args, &in); err != nil {
		return invBadArguments(err), StatusError, nil
	}
	if err := in.check(); err != nil {
		return invBadArguments(err), StatusError, nil
	}
	var answer map[string]any
	if err := t.api.Get(ctx, in.path("health"), url.Values{"environment": {in.Environment}}, &answer); err != nil {
		return invAPIFailure(ctx, err)
	}
	var res Result
	if ecs, ok := answer["ecs"].(map[string]any); ok {
		res.Notes = append(res.Notes, liveErrorNote("ECS", invString(ecs["error"]), "ecs:DescribeServices")...)
	}
	for _, fn := range invMaps(answer["lambda"]) {
		name := invString(fn["function"])
		res.Notes = append(res.Notes, liveErrorNote("Lambda "+name, invString(fn["error"]), "lambda:GetFunctionConfiguration, lambda:ListAliases")...)
		res.Notes = append(res.Notes, liveErrorNote("Lambda metrics of "+name, invString(fn["metrics_error"]), "cloudwatch:GetMetricData")...)
	}
	res.Rows = []Row{{Label: invString(answer["label"]), Fields: Pick(answer, "service", "environment", "read_at", "ecs", "lambda")}}
	return res, StatusOK, nil
}

type liveStopped struct{ api APIClient }

func (liveStopped) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "get_stopped_tasks",
		Description: "Read live from AWS the most recently stopped ECS tasks of one service in one environment: stop code, stopped reason " +
			"and each container's exit code and reason.",
		Schema: json.RawMessage(`{"type":"object","properties":{` + liveTargetProperties + `},"required":["service","environment"],"additionalProperties":false}`),
	}
}

func (t liveStopped) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in liveTarget
	if err := invDecodeArgs(args, &in); err != nil {
		return invBadArguments(err), StatusError, nil
	}
	if err := in.check(); err != nil {
		return invBadArguments(err), StatusError, nil
	}
	var answer map[string]any
	if err := t.api.Get(ctx, in.path("stopped-tasks"), url.Values{"environment": {in.Environment}}, &answer); err != nil {
		return invAPIFailure(ctx, err)
	}
	res := Result{Notes: liveErrorNote("Stopped tasks", invString(answer["error"]), "ecs:ListTasks, ecs:DescribeTasks")}
	res.Rows = []Row{{Label: invString(answer["label"]), Fields: Pick(answer, "service", "environment", "read_at", "tasks")}}
	return res, StatusOK, nil
}

type liveLogs struct{ api APIClient }

func (liveLogs) Def() provider.ToolDef {
	return provider.ToolDef{
		Name: "tail_service_logs",
		Description: "Read live from CloudWatch Logs the newest lines of one service in one environment. By default only lines that look " +
			"like errors in the last 15 minutes; set errors_only to false for every line, or q to a phrase to match.",
		Schema: json.RawMessage(`{"type":"object","properties":{` + liveTargetProperties + `,` +
			`"minutes":{"type":"integer","minimum":1,"maximum":60},"errors_only":{"type":"boolean"},` +
			`"q":{"type":"string","maxLength":200},"limit":{"type":"integer","minimum":1,"maximum":100}},` +
			`"required":["service","environment"],"additionalProperties":false}`),
	}
}

func (t liveLogs) Run(ctx context.Context, args json.RawMessage) (Result, Status, error) {
	var in struct {
		liveTarget
		Minutes    *int   `json:"minutes"`
		ErrorsOnly *bool  `json:"errors_only"`
		Query      string `json:"q"`
		Limit      *int   `json:"limit"`
	}
	if err := invDecodeArgs(args, &in); err != nil {
		return invBadArguments(err), StatusError, nil
	}
	if err := in.check(); err != nil {
		return invBadArguments(err), StatusError, nil
	}
	query := url.Values{"environment": {in.Environment}}
	if in.Minutes != nil {
		if *in.Minutes < 1 || *in.Minutes > liveMaxMinutes {
			return invBadArguments(fmt.Errorf("minutes must be between 1 and %d", liveMaxMinutes)), StatusError, nil
		}
		query.Set("minutes", strconv.Itoa(*in.Minutes))
	}
	if in.Limit != nil {
		if *in.Limit < 1 || *in.Limit > liveMaxLines {
			return invBadArguments(fmt.Errorf("limit must be between 1 and %d", liveMaxLines)), StatusError, nil
		}
		query.Set("limit", strconv.Itoa(*in.Limit))
	}
	if len(in.Query) > liveMaxMatch {
		return invBadArguments(fmt.Errorf("q must be at most %d characters", liveMaxMatch)), StatusError, nil
	}
	if in.Query != "" {
		query.Set("q", in.Query)
	}
	if in.ErrorsOnly != nil {
		query.Set("errors_only", strconv.FormatBool(*in.ErrorsOnly))
	}
	var answer map[string]any
	if err := t.api.Get(ctx, in.path("logs"), query, &answer); err != nil {
		return invAPIFailure(ctx, err)
	}
	label := invString(answer["label"])
	res := Result{Notes: liveErrorNote("Logs", invString(answer["error"]), "logs:FilterLogEvents")}
	lines, note := CapList(invMaps(answer["lines"]), MaxLogLines)
	if note != "" {
		res.Notes = append(res.Notes, note)
	}
	if truncated, _ := answer["truncated"].(bool); truncated {
		res.Notes = append(res.Notes, "the log answer was truncated: older matching lines were left out")
	}
	if notReached, _ := answer["window_not_reached"].(bool); notReached {
		res.Notes = append(res.Notes, "the lines read do not reach back to the start of the window: earlier matches may exist")
	}
	if groups, ok := answer["groups"].([]any); ok && len(groups) > 0 {
		names := make([]string, 0, len(groups))
		for _, group := range groups {
			names = append(names, invString(group))
		}
		res.Notes = append(res.Notes, "log groups read: "+strings.Join(names, ", "))
	}
	for _, line := range lines {
		res.Rows = append(res.Rows, Row{Label: label, Fields: map[string]any{
			"at": line["at"], "group": line["group"], "stream": line["stream"], "text": invString(line["message"]),
		}})
	}
	return res, StatusOK, nil
}

// liveErrorNote says what an AWS error code of a live read means. An access refusal names the IAM action the
// discovery role is missing, so the person can fix the role.
func liveErrorNote(what, code, actions string) []string {
	if code == "" {
		return nil
	}
	lower := strings.ToLower(code)
	if strings.Contains(lower, "accessdenied") || strings.Contains(lower, "unauthorized") {
		return []string{fmt.Sprintf("%s: AWS refused the read (%s); the read-only discovery role is probably missing %s", what, code, actions)}
	}
	return []string{fmt.Sprintf("%s: AWS answered %s", what, code)}
}
