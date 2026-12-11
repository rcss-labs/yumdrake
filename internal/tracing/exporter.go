package tracing

import (
	"context"
	"log/slog"

	"github.com/rcss-labs/yumdrake/internal/config"
)

// Options configures an Exporter. Stub: the fields are listed with the
// exporter task.
type Options struct{}

// Exporter batches spans and posts them over OTLP/HTTP. Stub.
type Exporter struct{}

// NewExporter returns an exporter. Stub.
func NewExporter(o Options) *Exporter { return &Exporter{} }

// FromConfig returns an exporter for the trace settings of a service. Stub.
func FromConfig(c config.Traces, service, version, instanceID string, log *slog.Logger) *Exporter {
	return &Exporter{}
}

// Emit queues a span. Stub.
func (e *Exporter) Emit(Span) {}

// Enabled reports whether the exporter sends anything. Stub.
func (e *Exporter) Enabled() bool { return false }

// Run sends queued spans until ctx ends. Stub.
func (e *Exporter) Run(ctx context.Context) {}

// Shutdown flushes what is queued. Stub.
func (e *Exporter) Shutdown(ctx context.Context) error { return nil }
