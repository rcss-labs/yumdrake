package notify

import (
	"context"
	"io"

	"github.com/rcss-labs/yumdrake/internal/metrics"
)

// The metric names of a deploy marker: one count per deploy or restore.
const (
	MetricDeployments = "Deployments"
	MetricRestores    = "Restores"
)

// MetricSink writes a marker as one CloudWatch embedded metric format line.
type MetricSink struct {
	Out       io.Writer         // standard output in production
	Namespace string            // metrics.Namespace
	Dims      map[string]string // YUMDRAKE_METRICS_DIMENSIONS; may be nil
}

// Send writes the marker's count with its service and environment as
// dimensions, and its run URL, job and version as properties. The marker's
// own Service and Environment win over the same keys in Dims, and Dims is not
// changed. A failed write is a retryable *MarkerError.
func (s MetricSink) Send(ctx context.Context, row MarkerRow) error {
	name := MetricDeployments
	if row.Marker.Restore {
		name = MetricRestores
	}
	dims := make(map[string]string, len(s.Dims)+2)
	for key, value := range s.Dims {
		dims[key] = value
	}
	dims["Service"] = row.Marker.Service
	dims["Environment"] = row.Marker.Environment

	props := map[string]string{"RunURL": row.Marker.RunURL, "Job": row.Marker.JobID}
	if row.Marker.Version != "" {
		props["Version"] = row.Marker.Version
	}

	samples := []metrics.Sample{{Name: name, Value: 1, Unit: "Count"}}
	if err := metrics.WriteWithProperties(s.Out, s.Namespace, dims, props, row.Marker.At, samples); err != nil {
		return &MarkerError{Code: "could not write the metric", Detail: err.Error()}
	}
	return nil
}
