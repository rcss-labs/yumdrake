package notify

import (
	"context"
	"time"
)

// DatadogSink posts a Datadog change event for each marker, through the
// Datadog v2 events intake (POST https://event-management-intake.<site>/api/v2/events)
// with the API key in the DD-API-KEY header.
type DatadogSink struct {
	// Secret reads the value of a stored secret by its name (NewSecretSource); nil means none can be read.
	Secret func(ctx context.Context, name string) (string, error)
	// BaseURL is the intake base of a site; nil means spec.DatadogIntakeBase. Tests point it at httptest.
	BaseURL func(site string) string
	// Timeout bounds the secret read and the call, each; 0 means 10 seconds.
	Timeout time.Duration
}

// Send posts the change event of row. It returns nil when Datadog answers 2xx,
// and a *MarkerError otherwise. The API key travels only in the DD-API-KEY
// header and never appears in an error.
func (s DatadogSink) Send(ctx context.Context, row MarkerRow) error {
	return &MarkerError{Code: "not implemented", Permanent: true}
}
