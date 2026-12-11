package config

import "time"

// MetricsExport says which metric outputs the orchestrator runs.
type MetricsExport struct{ EMF, Prometheus bool }

// Traces is the span export of one service (YUMDRAKE_TRACES and OTEL_*).
type Traces struct {
	Enabled            bool
	Endpoint           string // the full URL spans are posted to
	Headers            map[string]Secret
	Timeout            time.Duration
	Gzip               bool
	SampleRatio        float64 // 0 to 1
	ServiceName        string
	ResourceAttributes map[string]string
}

// metricsExport reads the list in variable. For now it accepts exactly "" and
// "emf"; the list of outputs is written with the configuration task.
func (l *loader) metricsExport(variable string) MetricsExport {
	switch l.getenv(variable) {
	case "":
		return MetricsExport{}
	case "emf":
		return MetricsExport{EMF: true}
	default:
		l.fail(variable, `must be "" or "emf"`)
		return MetricsExport{}
	}
}

// metricsListener reads the address and token of /metrics. Stub: leaves the
// zero value until the configuration task.
func (l *loader) metricsListener(cfg *Orchestrator) {}

// traces reads the trace export settings of service. Stub: leaves the zero
// value until the configuration task.
func (l *loader) traces(service string) Traces { return Traces{} }
