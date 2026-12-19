// Package lambdametrics evaluates the conditions of a lambda-check (and of a
// lambda-shift's check) against CloudWatch: the AWS/Lambda metrics of one
// function, alias or version over a window, and the state of named alarms.
// It is shared by the lambda-check executor and the lambda-shift executor, and
// reads only: it never changes a function, an alias or an alarm.
//
// Metrics are read with GetMetricData in one call per target, one query per
// metric, with one period covering the whole window. The dimensions are:
//
//   - the whole function: FunctionName;
//   - an alias or version (Target.Qualifier): FunctionName and Resource
//     ("<function>:<qualifier>");
//   - the version an alias sent traffic to (Target.ExecutedVersion, which a
//     lambda-shift uses on the new version): FunctionName, Resource
//     ("<function>:<alias>") and ExecutedVersion. AWS documents this
//     dimension for invocations through an alias, to compare the two versions
//     of a weighted alias. Throttles are counted for the whole alias even
//     then, since a throttled request never runs on a version.
//
// Invocations and Errors use Sum, Throttles Sum, Duration p99 and IteratorAge
// Maximum. The error rate is Errors / Invocations * 100 and is undefined
// (nil) without invocations.
//
// IAM actions called: cloudwatch:GetMetricData and cloudwatch:DescribeAlarms.
package lambdametrics

import (
	"context"
	"errors"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// CloudWatchAPI is the part of the CloudWatch client the evaluator (and the
// lambda-check and lambda-shift plans) use. *cloudwatch.Client satisfies it.
type CloudWatchAPI interface {
	GetMetricData(ctx context.Context, in *cloudwatch.GetMetricDataInput, opts ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error)
	DescribeAlarms(ctx context.Context, in *cloudwatch.DescribeAlarmsInput, opts ...func(*cloudwatch.Options)) (*cloudwatch.DescribeAlarmsOutput, error)
}

// Metric names and the namespace read.
const (
	Namespace         = "AWS/Lambda"
	MetricInvocations = "Invocations"
	MetricErrors      = "Errors"
	MetricThrottles   = "Throttles"
	MetricDuration    = "Duration"
	MetricIteratorAge = "IteratorAge"
	DimensionFunction = "FunctionName"
	DimensionResource = "Resource"
	DimensionExecuted = "ExecutedVersion"
	AlarmStateOK      = "OK"
	AlarmStateAlarm   = "ALARM"
	AlarmStateNoData  = "INSUFFICIENT_DATA"
	// AlarmStateNotFound is the state reported for a named alarm DescribeAlarms
	// does not return: it fails the check like ALARM.
	AlarmStateNotFound = "NOT_FOUND"
)

// Target is what one evaluation reads the metrics of.
type Target struct {
	Function string
	// Qualifier is an alias or version; "" reads the whole function.
	Qualifier string
	// ExecutedVersion, with Qualifier an alias, reads only the invocations that
	// alias sent to this version.
	ExecutedVersion string
}

// Measured is what the window held for a target. A pointer is nil when
// CloudWatch had no data point for the metric in the window (no traffic).
type Measured struct {
	Invocations float64 `json:"invocations"`
	Errors      float64 `json:"errors"`
	// ErrorRate is a percentage, nil without invocations.
	ErrorRate     *float64 `json:"error_rate,omitempty"`
	Throttles     float64  `json:"throttles"`
	P99Ms         *float64 `json:"p99_ms,omitempty"`
	IteratorAgeMs *float64 `json:"iterator_age_ms,omitempty"`
}

// MetricsVerdict is the evaluation of the metric conditions for one target.
type MetricsVerdict struct {
	Target   Target    `json:"target"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Measured Measured  `json:"measured"`
	// Failures say, one line each, which condition failed and by how much
	// ("error rate 4.2% is above 1%", "3 invocations, at least 10 are needed").
	// Empty means every metric condition passed.
	Failures []string `json:"failures,omitempty"`
}

// Passed says every metric condition held.
func (v MetricsVerdict) Passed() bool { return len(v.Failures) == 0 }

// AlarmState is one named alarm's state.
type AlarmState struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// AlarmsVerdict is the evaluation of check.Alarms.
type AlarmsVerdict struct {
	Alarms []AlarmState `json:"alarms,omitempty"`
	// Failures name each alarm that is not OK (INSUFFICIENT_DATA passes only
	// with AllowInsufficientData; a missing alarm never passes).
	Failures []string `json:"failures,omitempty"`
}

// Passed says every alarm held.
func (v AlarmsVerdict) Passed() bool { return len(v.Failures) == 0 }

// Evaluator evaluates a check against CloudWatch. Errors are failed or
// refused calls (the check could not be evaluated), never a failed condition.
type Evaluator interface {
	// Metrics reads target's metrics over [start, end) and judges the metric
	// conditions of check (MaxErrorRate, MaxThrottles, MaxP99Ms,
	// MaxIteratorAgeMs and the effective MinInvocations). Alarms are not read.
	Metrics(ctx context.Context, target Target, check spec.LambdaCheck, start, end time.Time) (MetricsVerdict, error)
	// Alarms reads the states of check.Alarms; with none it returns a passed
	// verdict without calling CloudWatch.
	Alarms(ctx context.Context, check spec.LambdaCheck) (AlarmsVerdict, error)
}

// ErrNotBuilt is returned by the placeholder evaluator until the package is built.
var ErrNotBuilt = errors.New("lambdametrics: the evaluator is not built yet")

// New returns the evaluator over api.
func New(api CloudWatchAPI) Evaluator { return evaluator{api: api} }

type evaluator struct{ api CloudWatchAPI }

func (evaluator) Metrics(context.Context, Target, spec.LambdaCheck, time.Time, time.Time) (MetricsVerdict, error) {
	return MetricsVerdict{}, ErrNotBuilt
}

func (evaluator) Alarms(context.Context, spec.LambdaCheck) (AlarmsVerdict, error) {
	return AlarmsVerdict{}, ErrNotBuilt
}
