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
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// CloudWatchAPI is the part of the CloudWatch client the evaluator (and the
// lambda-check and lambda-shift plans) use. *cloudwatch.Client satisfies it.
type CloudWatchAPI interface {
	GetMetricData(ctx context.Context, in *cloudwatch.GetMetricDataInput, opts ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error)
	DescribeAlarms(ctx context.Context, in *cloudwatch.DescribeAlarmsInput, opts ...func(*cloudwatch.Options)) (*cloudwatch.DescribeAlarmsOutput, error)
}

// maxPeriod is the longest window Metrics reads: a day, well beyond the hour
// a lambda-check window or a lambda-shift interval may be.
const maxPeriod = 24 * time.Hour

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

// ErrNotBuilt was returned by the placeholder evaluator before the package was
// built; nothing returns it now. It is kept so code written against the
// contract still compiles.
var ErrNotBuilt = errors.New("lambdametrics: the evaluator is not built yet")

// New returns the evaluator over api.
func New(api CloudWatchAPI) Evaluator { return evaluator{api: api} }

type evaluator struct{ api CloudWatchAPI }

const (
	queryInvocations = "invocations"
	queryErrors      = "errors"
	queryThrottles   = "throttles"
	queryDuration    = "duration"
	queryIteratorAge = "iteratorage"
	// alarmNamesPerCall is the most names DescribeAlarms takes in one call.
	alarmNamesPerCall = 100
)

func dimensions(function, resource, executed string) []cwtypes.Dimension {
	dims := []cwtypes.Dimension{{Name: aws.String(DimensionFunction), Value: aws.String(function)}}
	if resource != "" {
		dims = append(dims, cwtypes.Dimension{Name: aws.String(DimensionResource), Value: aws.String(function + ":" + resource)})
	}
	if executed != "" {
		dims = append(dims, cwtypes.Dimension{Name: aws.String(DimensionExecuted), Value: aws.String(executed)})
	}
	return dims
}

func query(id, metric, stat string, period int32, dims []cwtypes.Dimension) cwtypes.MetricDataQuery {
	return cwtypes.MetricDataQuery{
		Id:         aws.String(id),
		ReturnData: aws.Bool(true),
		MetricStat: &cwtypes.MetricStat{
			Metric: &cwtypes.Metric{Namespace: aws.String(Namespace), MetricName: aws.String(metric), Dimensions: dims},
			Period: aws.Int32(period),
			Stat:   aws.String(stat),
		},
	}
}

func (e evaluator) Metrics(ctx context.Context, target Target, check spec.LambdaCheck, start, end time.Time) (MetricsVerdict, error) {
	window := end.Sub(start)
	// One period covers the window; CloudWatch aligns periods of a minute or
	// more to whole minutes.
	period := max(time.Duration(math.Ceil(window.Minutes()))*time.Minute, time.Minute)
	// The window is aligned to whole minutes (the start is cut down), so it may
	// start up to 59s before the asked start and end up to 59s before the asked
	// end. For a shift that means the window can begin up to 59s before the
	// step's move and stop up to 59s early. That is harmless: the shift reads
	// the window only after the interval and the metric lag have passed, so the
	// seconds before the move hold no traffic on the new version (the leg also
	// filters on the executed version), and a few seconds fewer at the end
	// change a rate or a percentile by no more than the lag already allows.
	from := end.Add(-period).Truncate(time.Minute)
	to := from.Add(period)
	if period > maxPeriod {
		return MetricsVerdict{}, fmt.Errorf("lambdametrics: a window of %s is longer than the %s a check may read", window, maxPeriod)
	}
	seconds := int32(period / time.Second) //nolint:gosec // bounded by maxPeriod above

	all := dimensions(target.Function, target.Qualifier, target.ExecutedVersion)
	// A throttled request never runs on a version.
	whole := dimensions(target.Function, target.Qualifier, "")
	queries := []cwtypes.MetricDataQuery{
		query(queryInvocations, MetricInvocations, "Sum", seconds, all),
		query(queryErrors, MetricErrors, "Sum", seconds, all),
		query(queryThrottles, MetricThrottles, "Sum", seconds, whole),
	}
	if check.MaxP99Ms != nil {
		queries = append(queries, query(queryDuration, MetricDuration, "p99", seconds, all))
	}
	if check.MaxIteratorAgeMs != nil {
		queries = append(queries, query(queryIteratorAge, MetricIteratorAge, "Maximum", seconds, all))
	}

	sums := map[string]float64{}
	seen := map[string]bool{}
	var token *string
	for {
		out, err := e.api.GetMetricData(ctx, &cloudwatch.GetMetricDataInput{
			StartTime: aws.Time(from), EndTime: aws.Time(to), MetricDataQueries: queries, NextToken: token,
		})
		if err != nil {
			return MetricsVerdict{}, fmt.Errorf("lambdametrics: GetMetricData: %w", err)
		}
		for _, r := range out.MetricDataResults {
			id := aws.ToString(r.Id)
			for _, v := range r.Values {
				if id == queryDuration || id == queryIteratorAge {
					sums[id] = max(sums[id], v)
				} else {
					sums[id] += v
				}
				seen[id] = true
			}
		}
		if out.NextToken == nil {
			break
		}
		token = out.NextToken
	}

	m := Measured{Invocations: sums[queryInvocations], Errors: sums[queryErrors], Throttles: sums[queryThrottles]}
	if m.Invocations > 0 {
		rate := m.Errors * 100 / m.Invocations
		m.ErrorRate = &rate
	}
	if seen[queryDuration] {
		v := sums[queryDuration]
		m.P99Ms = &v
	}
	if seen[queryIteratorAge] {
		v := sums[queryIteratorAge]
		m.IteratorAgeMs = &v
	}

	verdict := MetricsVerdict{Target: target, Start: from, End: to, Measured: m}
	if needed := check.EffectiveMinInvocations(); m.Invocations < float64(needed) {
		verdict.Failures = append(verdict.Failures, fmt.Sprintf("%s invocations in %s, at least %d are needed", number(m.Invocations), shortDuration(window), needed))
	}
	if check.MaxErrorRate != nil && m.ErrorRate != nil && *m.ErrorRate > *check.MaxErrorRate {
		verdict.Failures = append(verdict.Failures, fmt.Sprintf("error rate %.1f%% is above the %s%% allowed", *m.ErrorRate, strconv.FormatFloat(*check.MaxErrorRate, 'f', -1, 64)))
	}
	if check.MaxThrottles != nil && m.Throttles > float64(*check.MaxThrottles) {
		verdict.Failures = append(verdict.Failures, fmt.Sprintf("%s throttles, at most %d are allowed", number(m.Throttles), *check.MaxThrottles))
	}
	if check.MaxP99Ms != nil && m.P99Ms != nil && *m.P99Ms > float64(*check.MaxP99Ms) {
		verdict.Failures = append(verdict.Failures, fmt.Sprintf("p99 duration %.0fms is above %dms", *m.P99Ms, *check.MaxP99Ms))
	}
	if check.MaxIteratorAgeMs != nil && m.IteratorAgeMs != nil && *m.IteratorAgeMs > float64(*check.MaxIteratorAgeMs) {
		verdict.Failures = append(verdict.Failures, fmt.Sprintf("iterator age %.0fms is above %dms", *m.IteratorAgeMs, *check.MaxIteratorAgeMs))
	}
	return verdict, nil
}

// number prints a count without decimals.
func number(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// shortDuration prints whole minutes and hours the short way: "5m", "1h".
func shortDuration(d time.Duration) string {
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d >= time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return d.String()
}

func (e evaluator) Alarms(ctx context.Context, check spec.LambdaCheck) (AlarmsVerdict, error) {
	var verdict AlarmsVerdict
	if len(check.Alarms) == 0 {
		return verdict, nil
	}
	states := map[string]string{}
	for i := 0; i < len(check.Alarms); i += alarmNamesPerCall {
		names := check.Alarms[i:min(i+alarmNamesPerCall, len(check.Alarms))]
		var token *string
		for {
			out, err := e.api.DescribeAlarms(ctx, &cloudwatch.DescribeAlarmsInput{
				AlarmNames: names,
				AlarmTypes: []cwtypes.AlarmType{cwtypes.AlarmTypeMetricAlarm, cwtypes.AlarmTypeCompositeAlarm},
				NextToken:  token,
			})
			if err != nil {
				return AlarmsVerdict{}, fmt.Errorf("lambdametrics: DescribeAlarms: %w", err)
			}
			for _, a := range out.MetricAlarms {
				states[aws.ToString(a.AlarmName)] = string(a.StateValue)
			}
			for _, a := range out.CompositeAlarms {
				states[aws.ToString(a.AlarmName)] = string(a.StateValue)
			}
			if out.NextToken == nil {
				break
			}
			token = out.NextToken
		}
	}
	for _, name := range check.Alarms {
		state, found := states[name]
		if !found {
			state = AlarmStateNotFound
		}
		verdict.Alarms = append(verdict.Alarms, AlarmState{Name: name, State: state})
		switch state {
		case AlarmStateOK:
		case AlarmStateNoData:
			if !check.AllowInsufficientData {
				verdict.Failures = append(verdict.Failures, fmt.Sprintf("alarm %s is in the %s state", name, state))
			}
		case AlarmStateNotFound:
			verdict.Failures = append(verdict.Failures, fmt.Sprintf("alarm %s was not found", name))
		default:
			verdict.Failures = append(verdict.Failures, fmt.Sprintf("alarm %s is in the %s state", name, state))
		}
	}
	return verdict, nil
}
