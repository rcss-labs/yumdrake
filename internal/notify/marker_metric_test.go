package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/metrics"
)

// decodeMetricLine parses one EMF line into its top-level members and its directive.
func decodeMetricLine(t *testing.T, line []byte) (map[string]json.RawMessage, struct {
	Timestamp         int64
	CloudWatchMetrics []struct {
		Namespace  string
		Dimensions [][]string
		Metrics    []struct{ Name string }
	}
}) {
	t.Helper()
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(line, &doc); err != nil {
		t.Fatalf("line is not a JSON object: %v\n%s", err, line)
	}
	var aws struct {
		Timestamp         int64
		CloudWatchMetrics []struct {
			Namespace  string
			Dimensions [][]string
			Metrics    []struct{ Name string }
		}
	}
	if err := json.Unmarshal(doc["_aws"], &aws); err != nil {
		t.Fatalf("_aws: %v", err)
	}
	return doc, aws
}

func deployMarker(restore bool) MarkerRow {
	return MarkerRow{Target: MarkerTargetMetric, Marker: Marker{
		Restore: restore, Service: "api", Environment: "prod", Version: "1.4.2", JobID: "deploy",
		RunID: 45, RunURL: "https://yd.example/runs/45", At: time.UnixMilli(1_700_000_000_123),
	}}
}

func TestMetricSinkWritesDeployments(t *testing.T) {
	var out bytes.Buffer
	sink := MetricSink{Out: &out, Namespace: metrics.Namespace, Dims: map[string]string{"Cluster": "main"}}
	if err := sink.Send(context.Background(), deployMarker(false)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	doc, aws := decodeMetricLine(t, out.Bytes())

	if got := string(doc[MetricDeployments]); got != "1" {
		t.Errorf("Deployments = %s, want 1", got)
	}
	if _, ok := doc[MetricRestores]; ok {
		t.Errorf("a deploy wrote a Restores member")
	}
	for key, want := range map[string]string{
		"Service": `"api"`, "Environment": `"prod"`, "Cluster": `"main"`,
		"RunURL": `"https://yd.example/runs/45"`, "Job": `"deploy"`, "Version": `"1.4.2"`,
	} {
		if got := string(doc[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
	if aws.Timestamp != 1_700_000_000_123 {
		t.Errorf("Timestamp = %d, want the marker's time in milliseconds", aws.Timestamp)
	}
	if len(aws.CloudWatchMetrics) != 1 {
		t.Fatalf("CloudWatchMetrics has %d entries, want 1", len(aws.CloudWatchMetrics))
	}
	d := aws.CloudWatchMetrics[0]
	if d.Namespace != metrics.Namespace {
		t.Errorf("Namespace = %q, want %q", d.Namespace, metrics.Namespace)
	}
	if len(d.Dimensions) != 1 || strings.Join(d.Dimensions[0], ",") != "Cluster,Environment,Service" {
		t.Errorf("Dimensions = %v, want one set Cluster, Environment, Service", d.Dimensions)
	}
}

func TestMetricSinkWritesRestores(t *testing.T) {
	var out bytes.Buffer
	sink := MetricSink{Out: &out, Namespace: metrics.Namespace}
	if err := sink.Send(context.Background(), deployMarker(true)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	doc, _ := decodeMetricLine(t, out.Bytes())
	if got := string(doc[MetricRestores]); got != "1" {
		t.Errorf("Restores = %s, want 1", got)
	}
	if _, ok := doc[MetricDeployments]; ok {
		t.Errorf("a restore wrote a Deployments member")
	}
}

func TestMetricSinkLeavesVersionOutWhenUnknown(t *testing.T) {
	var out bytes.Buffer
	row := deployMarker(false)
	row.Marker.Version = ""
	if err := (MetricSink{Out: &out, Namespace: metrics.Namespace}).Send(context.Background(), row); err != nil {
		t.Fatalf("Send: %v", err)
	}
	doc, _ := decodeMetricLine(t, out.Bytes())
	if _, ok := doc["Version"]; ok {
		t.Errorf("Version is present although the version is not known")
	}
}

func TestMetricSinkDoesNotChangeDims(t *testing.T) {
	dims := map[string]string{"Cluster": "main"}
	sink := MetricSink{Out: &bytes.Buffer{}, Namespace: metrics.Namespace, Dims: dims}
	if err := sink.Send(context.Background(), deployMarker(false)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if len(dims) != 1 || dims["Cluster"] != "main" {
		t.Errorf("Dims = %v after Send, want the map unchanged", dims)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestMetricSinkWriteErrorIsRetryable(t *testing.T) {
	err := MetricSink{Out: failingWriter{}, Namespace: metrics.Namespace}.Send(context.Background(), deployMarker(false))
	var merr *MarkerError
	if !errors.As(err, &merr) {
		t.Fatalf("Send error = %v, want a *MarkerError", err)
	}
	if merr.Code != "could not write the metric" {
		t.Errorf("Code = %q, want %q", merr.Code, "could not write the metric")
	}
	if merr.Permanent {
		t.Errorf("Permanent = true, want a retryable error")
	}
}

func TestMetricSinkInvalidMetricIsPermanent(t *testing.T) {
	var out bytes.Buffer
	sink := MetricSink{Out: &out, Namespace: metrics.Namespace, Dims: map[string]string{"RunURL": "x"}}
	err := sink.Send(context.Background(), deployMarker(false))
	var merr *MarkerError
	if !errors.As(err, &merr) {
		t.Fatalf("Send error = %v, want a *MarkerError", err)
	}
	if merr.Code != "the metric is not valid" || !merr.Permanent {
		t.Errorf("got code %q permanent %v, want a permanent %q", merr.Code, merr.Permanent, "the metric is not valid")
	}
	if out.Len() != 0 {
		t.Errorf("wrote %q for an invalid metric, want nothing", out.String())
	}
}

func TestMetricSinkServiceAndEnvironmentWinOverDims(t *testing.T) {
	var out bytes.Buffer
	sink := MetricSink{Out: &out, Namespace: metrics.Namespace, Dims: map[string]string{"Service": "other", "Environment": "other"}}
	if err := sink.Send(context.Background(), deployMarker(false)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	doc, _ := decodeMetricLine(t, out.Bytes())
	if got := string(doc["Service"]); got != `"api"` {
		t.Errorf("Service = %s, want the marker's api", got)
	}
	if got := string(doc["Environment"]); got != `"prod"` {
		t.Errorf("Environment = %s, want the marker's prod", got)
	}
}
