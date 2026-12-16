package deploy

import (
	"strings"
	"testing"
)

// ecsResourceBlock returns the body of the top-level block in ecs.tf with the given header.
func ecsResourceBlock(t *testing.T, header string) string {
	t.Helper()
	for _, block := range topLevelBlocks(readFile(t, ecsTerraform)) {
		if block.header == header {
			return block.body
		}
	}
	t.Fatalf("%s has no block %q", ecsTerraform, header)
	return ""
}

func TestRunnerScalingCooldownsComeFromVariables(t *testing.T) {
	policy := ecsResourceBlock(t, `resource "aws_appautoscaling_policy" "runner_utilization" {`)
	for _, want := range []string{
		"scale_out_cooldown = var.runner_scale_out_cooldown_seconds",
		"scale_in_cooldown  = var.runner_scale_in_cooldown_seconds",
	} {
		if !strings.Contains(policy, want) {
			t.Errorf("runner_utilization policy must contain %q", want)
		}
	}
	for _, literal := range []string{"scale_out_cooldown = 60", "scale_in_cooldown  = 300"} {
		if strings.Contains(policy, literal) {
			t.Errorf("runner_utilization policy must not hard-code %q", literal)
		}
	}
}

func TestRunnerStopTimeoutComesFromAVariable(t *testing.T) {
	runner := ecsResourceBlock(t, `resource "aws_ecs_task_definition" "runner" {`)
	if !strings.Contains(runner, "stopTimeout            = var.runner_stop_timeout_seconds") {
		t.Error("runner task definition stopTimeout must come from var.runner_stop_timeout_seconds")
	}
	orchestrator := ecsResourceBlock(t, `resource "aws_ecs_task_definition" "orchestrator" {`)
	if !strings.Contains(orchestrator, "stopTimeout            = 30") {
		t.Error("orchestrator task definition stopTimeout must stay at 30")
	}
}

func TestRunnerShutdownTimeoutIsShorterThanTheStopTimeout(t *testing.T) {
	text := readFile(t, ecsTerraform)
	const entry = `{ name = "YUMDRAKE_SHUTDOWN_TIMEOUT", value = "${var.runner_stop_timeout_seconds - 30}s" },`
	if n := strings.Count(text, "YUMDRAKE_SHUTDOWN_TIMEOUT"); n != 1 {
		t.Fatalf("%s mentions YUMDRAKE_SHUTDOWN_TIMEOUT %d times, want once", ecsTerraform, n)
	}
	start := strings.Index(text, "runner_environment = concat(")
	if start < 0 {
		t.Fatalf("%s has no runner_environment = concat( block", ecsTerraform)
	}
	rest := text[start:]
	end := strings.Index(rest, "local.tracing_environment)")
	if end < 0 {
		t.Fatalf("%s: runner_environment has no local.tracing_environment) after it", ecsTerraform)
	}
	if !strings.Contains(rest[:end], entry) {
		t.Errorf("runner_environment must contain %s", entry)
	}
}

func TestRunnerScalingVariablesAreValidated(t *testing.T) {
	defaults := map[string]string{
		"runner_scale_out_cooldown_seconds": "60",
		"runner_scale_in_cooldown_seconds":  "300",
		"runner_stop_timeout_seconds":       "120",
	}
	for name, value := range defaults {
		block := variableBlock(t, name)
		if !strings.Contains(block, "validation {") {
			t.Errorf("variable %s must have a validation block", name)
		}
		if !strings.Contains(block, "default     = "+value) {
			t.Errorf("variable %s must default to %s", name, value)
		}
	}
	// The bounds are load-bearing: the runner's shutdown timeout is the stop
	// timeout - 30 s, so 40 leaves legs at least 10 s (at 30 or less the runner
	// refuses to start), and Fargate allows at most 120 s.
	conditions := map[string]string{
		"runner_scale_out_cooldown_seconds": "var.runner_scale_out_cooldown_seconds >= 0 && var.runner_scale_out_cooldown_seconds <= 3600",
		"runner_scale_in_cooldown_seconds":  "var.runner_scale_in_cooldown_seconds >= 0 && var.runner_scale_in_cooldown_seconds <= 3600",
		"runner_stop_timeout_seconds":       "var.runner_stop_timeout_seconds >= 40 && var.runner_stop_timeout_seconds <= 120",
		"runner_max_count":                  "var.runner_max_count >= var.runner_min_count",
		"runner_min_count":                  "var.runner_min_count >= 1",
	}
	for name, condition := range conditions {
		if !strings.Contains(variableBlock(t, name), condition) {
			t.Errorf("variable %s must be validated with %q", name, condition)
		}
	}
}

func TestMetricsIntervalComesFromAValidatedVariable(t *testing.T) {
	block := variableBlock(t, "metrics_interval_seconds")
	if !strings.Contains(block, "default     = 60") {
		t.Error("metrics_interval_seconds must default to 60, which keeps the metrics as they were")
	}
	// The same rule as YUMDRAKE_METRICS_INTERVAL: 10, 30 or a multiple of 60.
	const condition = "var.metrics_interval_seconds == 10 || var.metrics_interval_seconds == 30 || (var.metrics_interval_seconds >= 60 && var.metrics_interval_seconds % 60 == 0)"
	if !strings.Contains(block, condition) {
		t.Errorf("variable metrics_interval_seconds must be validated with %q", condition)
	}
	text := readFile(t, ecsTerraform)
	const entry = `{ name = "YUMDRAKE_METRICS_INTERVAL", value = "${var.metrics_interval_seconds}s" },`
	if n := strings.Count(text, "YUMDRAKE_METRICS_INTERVAL"); n != 1 || !strings.Contains(text, entry) {
		t.Errorf("%s must set YUMDRAKE_METRICS_INTERVAL once, as %s", ecsTerraform, entry)
	}
}

// Application Auto Scaling target tracking evaluates metrics at one-minute
// granularity: its API (and so the provider) has no period for a customized
// metric. A period here would be a schema error, so the policy must not have one.
func TestRunnerScalingPolicyHasNoPeriod(t *testing.T) {
	policy := ecsResourceBlock(t, `resource "aws_appautoscaling_policy" "runner_utilization" {`)
	if strings.Contains(policy, "period") {
		t.Error("the runner_utilization policy must not set a period: Application Auto Scaling target tracking has none")
	}
}

func TestRunnerFastScaleOutIsOffByDefaultAndNeedsAShortInterval(t *testing.T) {
	block := variableBlock(t, "runner_fast_scale_out")
	if !strings.Contains(block, "type        = bool") || !strings.Contains(block, "default     = false") {
		t.Error("runner_fast_scale_out must be a bool that defaults to false")
	}
	if !strings.Contains(block, "validation {") {
		t.Fatal("runner_fast_scale_out must have a validation block")
	}
	const condition = "!var.runner_fast_scale_out || var.metrics_interval_seconds == 10 || var.metrics_interval_seconds == 30"
	if !strings.Contains(block, condition) {
		t.Errorf("runner_fast_scale_out must be validated with %q", condition)
	}
	if !strings.Contains(block, "metrics_interval_seconds") || !strings.Contains(block, "error_message") {
		t.Error("the validation must explain that metrics_interval_seconds of 10 or 30 is required")
	}
}

func TestRunnerFastScaleOutPolicyIsAStepPolicyOnTheRunnerTarget(t *testing.T) {
	policy := ecsResourceBlock(t, `resource "aws_appautoscaling_policy" "runner_fast_scale_out" {`)
	for _, want := range []string{
		"count = var.runner_fast_scale_out ? 1 : 0",
		`policy_type        = "StepScaling"`,
		"service_namespace  = aws_appautoscaling_target.runner.service_namespace",
		"scalable_dimension = aws_appautoscaling_target.runner.scalable_dimension",
		"resource_id        = aws_appautoscaling_target.runner.resource_id",
		`adjustment_type         = "ChangeInCapacity"`,
		`metric_aggregation_type = "Maximum"`,
		"cooldown                = 60",
	} {
		if !strings.Contains(policy, want) {
			t.Errorf("runner_fast_scale_out policy must contain %q", want)
		}
	}
	// Bounds are relative to the alarm threshold of 100: utilization 100-200
	// adds 1, 200-400 adds 2, above 400 adds 4.
	steps := []string{
		"metric_interval_lower_bound = 0\n      metric_interval_upper_bound = 100\n      scaling_adjustment          = 1",
		"metric_interval_lower_bound = 100\n      metric_interval_upper_bound = 300\n      scaling_adjustment          = 2",
		"metric_interval_lower_bound = 300\n      scaling_adjustment          = 4",
	}
	for _, step := range steps {
		if !strings.Contains(policy, step) {
			t.Errorf("runner_fast_scale_out policy must contain the step\n%s", step)
		}
	}
	if n := strings.Count(policy, "step_adjustment {"); n != 3 {
		t.Errorf("runner_fast_scale_out policy has %d steps, want 3", n)
	}
}

func TestRunnerFastScaleOutAlarmWatchesTheMetricAtTheMetricsInterval(t *testing.T) {
	alarm := ecsResourceBlock(t, `resource "aws_cloudwatch_metric_alarm" "runner_fast_scale_out" {`)
	for _, want := range []string{
		"count = var.runner_fast_scale_out ? 1 : 0",
		`alarm_name          = "${local.name}-runner-fast-scale-out"`,
		`namespace           = "Yumdrake"`,
		`metric_name         = "RunnerUtilization"`,
		"dimensions          = var.metric_dimensions",
		`statistic           = "Maximum"`,
		"period              = var.metrics_interval_seconds",
		"evaluation_periods  = 3",
		"datapoints_to_alarm = 3",
		"threshold           = 100",
		`comparison_operator = "GreaterThanThreshold"`,
		`treat_missing_data  = "notBreaching"`,
		"alarm_actions = [aws_appautoscaling_policy.runner_fast_scale_out[0].arn]",
	} {
		if !strings.Contains(alarm, want) {
			t.Errorf("runner_fast_scale_out alarm must contain %q", want)
		}
	}
}

// Changing runner_on_demand_count changes the service's capacity provider strategy. Without
// force_new_deployment the AWS provider replaces the whole runner service for that, which
// stops every runner at once; with it the change rolls out as a deployment in place.
func TestRunnerServiceChangesItsCapacityProvidersInPlace(t *testing.T) {
	service := ecsResourceBlock(t, `resource "aws_ecs_service" "runner" {`)
	if !strings.Contains(service, "force_new_deployment = true") {
		t.Errorf("runner service must set force_new_deployment = true")
	}
}
