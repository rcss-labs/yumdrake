//go:build floci

package lambdametrics

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

func put(t *testing.T, cw *cloudwatch.Client, name string, value float64, at time.Time, dims []cwtypes.Dimension) {
	t.Helper()
	_, err := cw.PutMetricData(context.Background(), &cloudwatch.PutMetricDataInput{
		Namespace: aws.String(Namespace),
		MetricData: []cwtypes.MetricDatum{{
			MetricName: aws.String(name), Value: aws.Float64(value), Timestamp: aws.Time(at), Dimensions: dims, Unit: cwtypes.StandardUnitCount,
		}},
	})
	if err != nil {
		t.Fatalf("PutMetricData %s: %v", name, err)
	}
}

func TestFlociMetricsAndAlarms(t *testing.T) {
	w := awstest.New(t)
	account := w.Account(awstest.RandomAccountID())
	cw := cloudwatch.NewFromConfig(account.AWSConfig("us-east-1"))
	fn := "yd-check-" + awstest.RandomSuffix()
	at := time.Now().Add(-2 * time.Minute)
	alias := dimensions(fn, "live", "")
	executed := dimensions(fn, "live", "7")
	put(t, cw, MetricInvocations, 100, at, executed)
	put(t, cw, MetricErrors, 5, at, executed)
	put(t, cw, MetricThrottles, 2, at, alias)

	e := New(cw)
	end := time.Now().Add(time.Minute)
	target := Target{Function: fn, Qualifier: "live", ExecutedVersion: "7"}
	v, err := e.Metrics(context.Background(), target, spec.LambdaCheck{MaxErrorRate: ptr(1.0), MaxThrottles: ptr(int64(5))}, end.Add(-5*time.Minute), end)
	if err != nil {
		t.Fatal(err)
	}
	if v.Measured.Invocations != 100 || v.Measured.Errors != 5 || v.Measured.Throttles != 2 {
		t.Fatalf("measured %+v", v.Measured)
	}
	if len(v.Failures) != 1 || v.Failures[0] != "error rate 5.0% is above the 1% allowed" {
		t.Fatalf("failures %v", v.Failures)
	}

	alarmName := "yd-check-alarm-" + awstest.RandomSuffix()
	_, err = cw.PutMetricAlarm(context.Background(), &cloudwatch.PutMetricAlarmInput{
		AlarmName: aws.String(alarmName), Namespace: aws.String(Namespace), MetricName: aws.String(MetricErrors),
		Dimensions: dimensions(fn, "", ""), Statistic: cwtypes.StatisticSum, Period: aws.Int32(60), EvaluationPeriods: aws.Int32(1),
		Threshold: aws.Float64(1), ComparisonOperator: cwtypes.ComparisonOperatorGreaterThanThreshold,
	})
	if err != nil {
		t.Fatal(err)
	}
	av, err := e.Alarms(context.Background(), spec.LambdaCheck{Alarms: []string{alarmName, "missing-" + alarmName}})
	if err != nil {
		t.Fatal(err)
	}
	if len(av.Alarms) != 2 || av.Alarms[0].State != AlarmStateNoData || av.Alarms[1].State != AlarmStateNotFound || len(av.Failures) != 2 {
		t.Fatalf("alarms %+v failures %v", av.Alarms, av.Failures)
	}
}
