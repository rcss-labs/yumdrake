package lambdametrics

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

type fakeCW struct {
	values    map[string][]float64 // metric name -> values (absent: no data)
	pages     [][]cwtypes.MetricDataResult
	metricIn  []*cloudwatch.GetMetricDataInput
	metricErr error
	alarmsIn  []*cloudwatch.DescribeAlarmsInput
	metric    []cwtypes.MetricAlarm
	composite []cwtypes.CompositeAlarm
	alarmErr  error
}

func (f *fakeCW) GetMetricData(_ context.Context, in *cloudwatch.GetMetricDataInput, _ ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error) {
	f.metricIn = append(f.metricIn, in)
	if f.metricErr != nil {
		return nil, f.metricErr
	}
	if f.pages != nil {
		i := len(f.metricIn) - 1
		out := &cloudwatch.GetMetricDataOutput{MetricDataResults: f.pages[i]}
		if i+1 < len(f.pages) {
			out.NextToken = aws.String("next")
		}
		return out, nil
	}
	out := &cloudwatch.GetMetricDataOutput{}
	for _, q := range in.MetricDataQueries {
		out.MetricDataResults = append(out.MetricDataResults, cwtypes.MetricDataResult{Id: q.Id, Values: f.values[*q.MetricStat.Metric.MetricName]})
	}
	return out, nil
}

func (f *fakeCW) DescribeAlarms(_ context.Context, in *cloudwatch.DescribeAlarmsInput, _ ...func(*cloudwatch.Options)) (*cloudwatch.DescribeAlarmsOutput, error) {
	f.alarmsIn = append(f.alarmsIn, in)
	if f.alarmErr != nil {
		return nil, f.alarmErr
	}
	out := &cloudwatch.DescribeAlarmsOutput{}
	for _, a := range f.metric {
		if contains(in.AlarmNames, *a.AlarmName) {
			out.MetricAlarms = append(out.MetricAlarms, a)
		}
	}
	for _, a := range f.composite {
		if contains(in.AlarmNames, *a.AlarmName) {
			out.CompositeAlarms = append(out.CompositeAlarms, a)
		}
	}
	return out, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func ptr[T any](v T) *T { return &v }

var (
	end   = time.Date(2026, 12, 19, 10, 7, 30, 0, time.UTC)
	start = end.Add(-5 * time.Minute)
)

func run(t *testing.T, f *fakeCW, target Target, check spec.LambdaCheck) MetricsVerdict {
	t.Helper()
	v, err := New(f).Metrics(context.Background(), target, check, start, end)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestQueriesFollowTheConditions(t *testing.T) {
	f := &fakeCW{values: map[string][]float64{"Invocations": {100}}}
	run(t, f, Target{Function: "fn"}, spec.LambdaCheck{})
	if len(f.metricIn) != 1 {
		t.Fatalf("calls = %d", len(f.metricIn))
	}
	names := queryNames(f.metricIn[0])
	if strings.Join(names, ",") != "Invocations,Errors,Throttles" {
		t.Fatalf("queries = %v", names)
	}
	f = &fakeCW{}
	run(t, f, Target{Function: "fn"}, spec.LambdaCheck{MaxP99Ms: ptr(int64(500)), MaxIteratorAgeMs: ptr(int64(10))})
	if got := strings.Join(queryNames(f.metricIn[0]), ","); got != "Invocations,Errors,Throttles,Duration,IteratorAge" {
		t.Fatalf("queries = %s", got)
	}
	for _, q := range f.metricIn[0].MetricDataQueries {
		switch *q.MetricStat.Metric.MetricName {
		case "Duration":
			if *q.MetricStat.Stat != "p99" {
				t.Fatalf("duration stat %s", *q.MetricStat.Stat)
			}
		case "IteratorAge":
			if *q.MetricStat.Stat != "Maximum" {
				t.Fatalf("age stat %s", *q.MetricStat.Stat)
			}
		default:
			if *q.MetricStat.Stat != "Sum" {
				t.Fatalf("stat %s", *q.MetricStat.Stat)
			}
		}
	}
}

func queryNames(in *cloudwatch.GetMetricDataInput) []string {
	var names []string
	for _, q := range in.MetricDataQueries {
		names = append(names, *q.MetricStat.Metric.MetricName)
	}
	return names
}

func dims(q cwtypes.MetricDataQuery) map[string]string {
	m := map[string]string{}
	for _, d := range q.MetricStat.Metric.Dimensions {
		m[*d.Name] = *d.Value
	}
	return m
}

func TestDimensions(t *testing.T) {
	cases := []struct {
		name   string
		target Target
		inv    map[string]string
		thr    map[string]string
	}{
		{"function", Target{Function: "fn"}, map[string]string{"FunctionName": "fn"}, map[string]string{"FunctionName": "fn"}},
		{"alias", Target{Function: "fn", Qualifier: "live"}, map[string]string{"FunctionName": "fn", "Resource": "fn:live"}, map[string]string{"FunctionName": "fn", "Resource": "fn:live"}},
		{"executed", Target{Function: "fn", Qualifier: "live", ExecutedVersion: "7"},
			map[string]string{"FunctionName": "fn", "Resource": "fn:live", "ExecutedVersion": "7"},
			map[string]string{"FunctionName": "fn", "Resource": "fn:live"}},
	}
	for _, c := range cases {
		f := &fakeCW{}
		run(t, f, c.target, spec.LambdaCheck{})
		for _, q := range f.metricIn[0].MetricDataQueries {
			want := c.inv
			if *q.MetricStat.Metric.MetricName == "Throttles" {
				want = c.thr
			}
			got := dims(q)
			if len(got) != len(want) {
				t.Fatalf("%s %s dims = %v", c.name, *q.MetricStat.Metric.MetricName, got)
			}
			for k, v := range want {
				if got[k] != v {
					t.Fatalf("%s %s dims = %v", c.name, *q.MetricStat.Metric.MetricName, got)
				}
			}
		}
	}
}

func TestPeriodCoversTheWindowInWholeMinutes(t *testing.T) {
	f := &fakeCW{}
	run(t, f, Target{Function: "fn"}, spec.LambdaCheck{})
	in := f.metricIn[0]
	if *in.MetricDataQueries[0].MetricStat.Period != 300 {
		t.Fatalf("period %d", *in.MetricDataQueries[0].MetricStat.Period)
	}
	if in.EndTime.Sub(*in.StartTime) != 5*time.Minute || in.StartTime.Second() != 0 {
		t.Fatalf("range %v - %v", in.StartTime, in.EndTime)
	}
	f = &fakeCW{}
	_, _ = New(f).Metrics(context.Background(), Target{Function: "fn"}, spec.LambdaCheck{}, end.Add(-90*time.Second), end)
	if p := *f.metricIn[0].MetricDataQueries[0].MetricStat.Period; p != 120 {
		t.Fatalf("period %d", p)
	}
	f = &fakeCW{}
	_, _ = New(f).Metrics(context.Background(), Target{Function: "fn"}, spec.LambdaCheck{}, end.Add(-10*time.Second), end)
	if p := *f.metricIn[0].MetricDataQueries[0].MetricStat.Period; p != 60 {
		t.Fatalf("period %d", p)
	}
}

func TestBoundaries(t *testing.T) {
	cases := []struct {
		name   string
		values map[string][]float64
		check  spec.LambdaCheck
		fail   string // "" passes
	}{
		{"error rate equal passes", map[string][]float64{"Invocations": {100}, "Errors": {1}}, spec.LambdaCheck{MaxErrorRate: ptr(1.0)}, ""},
		{"error rate above", map[string][]float64{"Invocations": {1000}, "Errors": {42}}, spec.LambdaCheck{MaxErrorRate: ptr(1.0)}, "error rate 4.2% is above the 1% allowed"},
		{"throttles equal passes", map[string][]float64{"Invocations": {5}, "Throttles": {2}}, spec.LambdaCheck{MaxThrottles: ptr(int64(2))}, ""},
		{"throttles above", map[string][]float64{"Invocations": {5}, "Throttles": {3}}, spec.LambdaCheck{MaxThrottles: ptr(int64(2))}, "3 throttles, at most 2 are allowed"},
		{"p99 equal passes", map[string][]float64{"Invocations": {5}, "Duration": {500}}, spec.LambdaCheck{MaxP99Ms: ptr(int64(500))}, ""},
		{"p99 above", map[string][]float64{"Invocations": {5}, "Duration": {812.4}}, spec.LambdaCheck{MaxP99Ms: ptr(int64(500))}, "p99 duration 812ms is above 500ms"},
		{"age equal passes", map[string][]float64{"Invocations": {5}, "IteratorAge": {100}}, spec.LambdaCheck{MaxIteratorAgeMs: ptr(int64(100))}, ""},
		{"age above", map[string][]float64{"Invocations": {5}, "IteratorAge": {101}}, spec.LambdaCheck{MaxIteratorAgeMs: ptr(int64(100))}, "iterator age 101ms is above 100ms"},
		{"min invocations equal passes", map[string][]float64{"Invocations": {10}}, spec.LambdaCheck{MinInvocations: ptr(int64(10))}, ""},
		{"min invocations below", map[string][]float64{"Invocations": {3}}, spec.LambdaCheck{MinInvocations: ptr(int64(10))}, "3 invocations in 5m, at least 10 are needed"},
		{"default min invocations", nil, spec.LambdaCheck{}, "0 invocations in 5m, at least 1 are needed"},
		{"min 0 no traffic passes", nil, spec.LambdaCheck{MinInvocations: ptr(int64(0)), MaxErrorRate: ptr(0.0), MaxP99Ms: ptr(int64(1))}, ""},
	}
	for _, c := range cases {
		v := run(t, &fakeCW{values: c.values}, Target{Function: "fn"}, c.check)
		if c.fail == "" {
			if !v.Passed() {
				t.Errorf("%s: failed %v", c.name, v.Failures)
			}
			continue
		}
		if len(v.Failures) != 1 || v.Failures[0] != c.fail {
			t.Errorf("%s: failures %q, want %q", c.name, v.Failures, c.fail)
		}
	}
}

func TestMeasuredWithoutData(t *testing.T) {
	v := run(t, &fakeCW{}, Target{Function: "fn"}, spec.LambdaCheck{MaxP99Ms: ptr(int64(5))})
	m := v.Measured
	if m.Invocations != 0 || m.ErrorRate != nil || m.P99Ms != nil || m.IteratorAgeMs != nil {
		t.Fatalf("measured %+v", m)
	}
	v = run(t, &fakeCW{values: map[string][]float64{"Invocations": {200}, "Errors": {5}, "Duration": {80}}}, Target{Function: "fn"}, spec.LambdaCheck{MaxP99Ms: ptr(int64(500))})
	if *v.Measured.ErrorRate != 2.5 || *v.Measured.P99Ms != 80 || v.Measured.IteratorAgeMs != nil {
		t.Fatalf("measured %+v", v.Measured)
	}
	if !v.Start.Equal(start.Truncate(time.Minute)) && v.End.Sub(v.Start) != 5*time.Minute {
		t.Fatalf("range %v %v", v.Start, v.End)
	}
}

func TestSeveralFailuresAndPagination(t *testing.T) {
	f := &fakeCW{pages: [][]cwtypes.MetricDataResult{
		{{Id: aws.String("invocations"), Values: []float64{60}}, {Id: aws.String("errors"), Values: []float64{30}}},
		{{Id: aws.String("invocations"), Values: []float64{40}}, {Id: aws.String("throttles"), Values: []float64{9}}},
	}}
	v := run(t, f, Target{Function: "fn"}, spec.LambdaCheck{MaxErrorRate: ptr(1.0), MaxThrottles: ptr(int64(0))})
	if len(f.metricIn) != 2 || *f.metricIn[1].NextToken != "next" {
		t.Fatalf("calls %d", len(f.metricIn))
	}
	if v.Measured.Invocations != 100 || v.Measured.Errors != 30 || v.Measured.Throttles != 9 {
		t.Fatalf("measured %+v", v.Measured)
	}
	if len(v.Failures) != 2 {
		t.Fatalf("failures %v", v.Failures)
	}
}

func TestMetricErrorIsWrapped(t *testing.T) {
	boom := errors.New("boom")
	_, err := New(&fakeCW{metricErr: boom}).Metrics(context.Background(), Target{Function: "fn"}, spec.LambdaCheck{}, start, end)
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "GetMetricData") {
		t.Fatalf("err %v", err)
	}
}

func alarm(name, state string) cwtypes.MetricAlarm {
	return cwtypes.MetricAlarm{AlarmName: aws.String(name), StateValue: cwtypes.StateValue(state)}
}

func TestAlarms(t *testing.T) {
	f := &fakeCW{
		metric:    []cwtypes.MetricAlarm{alarm("ok", "OK"), alarm("bad", "ALARM"), alarm("nodata", "INSUFFICIENT_DATA")},
		composite: []cwtypes.CompositeAlarm{{AlarmName: aws.String("comp"), StateValue: cwtypes.StateValueOk}},
	}
	e := New(f)
	v, err := e.Alarms(context.Background(), spec.LambdaCheck{Alarms: []string{"ok", "comp", "bad", "nodata", "gone"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"alarm bad is in the ALARM state",
		"alarm nodata is in the INSUFFICIENT_DATA state",
		"alarm gone was not found",
	}
	if strings.Join(v.Failures, "|") != strings.Join(want, "|") {
		t.Fatalf("failures %q", v.Failures)
	}
	if len(v.Alarms) != 5 || v.Alarms[1].State != "OK" || v.Alarms[4].State != AlarmStateNotFound {
		t.Fatalf("alarms %+v", v.Alarms)
	}
	v, _ = e.Alarms(context.Background(), spec.LambdaCheck{Alarms: []string{"nodata"}, AllowInsufficientData: true})
	if !v.Passed() {
		t.Fatalf("failures %v", v.Failures)
	}
	if len(f.alarmsIn[0].AlarmTypes) != 2 {
		t.Fatalf("alarm types %v", f.alarmsIn[0].AlarmTypes)
	}
}

func TestAlarmsNoneNoCall(t *testing.T) {
	f := &fakeCW{}
	v, err := New(f).Alarms(context.Background(), spec.LambdaCheck{})
	if err != nil || !v.Passed() || len(f.alarmsIn) != 0 {
		t.Fatalf("%v %v %d", v, err, len(f.alarmsIn))
	}
}

func TestAlarmsChunkedBy100(t *testing.T) {
	f := &fakeCW{}
	var names []string
	for i := 0; i < 150; i++ {
		names = append(names, "a"+string(rune('A'+i%26))+strings.Repeat("x", i/26))
	}
	_, err := New(f).Alarms(context.Background(), spec.LambdaCheck{Alarms: names})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.alarmsIn) != 2 || len(f.alarmsIn[0].AlarmNames) != 100 || len(f.alarmsIn[1].AlarmNames) != 50 {
		t.Fatalf("calls %d", len(f.alarmsIn))
	}
}

func TestAlarmErrorIsWrapped(t *testing.T) {
	boom := errors.New("boom")
	_, err := New(&fakeCW{alarmErr: boom}).Alarms(context.Background(), spec.LambdaCheck{Alarms: []string{"a"}})
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "DescribeAlarms") {
		t.Fatalf("err %v", err)
	}
}
