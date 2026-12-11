package runner

import "github.com/rcss-labs/yumdrake/internal/tracing"

// WithTracer sets where the runner sends its leg and operation spans. A nil
// tracer keeps tracing.Noop. Call it before Run.
func (r *Runner) WithTracer(t tracing.Tracer) *Runner {
	if t != nil {
		r.tracer = t
	}
	return r
}
