package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// KindMarkerPrefix starts the kind of an outbox row that is a deploy marker.
// Markers are a queue of their own: they never hold back a Slack message or a
// webhook call, and a marker that cannot be delivered never touches the run.
const KindMarkerPrefix = "marker:"

// The targets a marker is sent to.
const (
	// MarkerTargetMetric is a Deployments or Restores metric in the EMF output.
	MarkerTargetMetric = "metric"
	// MarkerTargetDashboard is a vertical annotation on a CloudWatch dashboard.
	MarkerTargetDashboard = "dashboard"
	// MarkerTargetCoralogix is a Coralogix version tag.
	MarkerTargetCoralogix = "coralogix"
	// MarkerTargetGrafana is a Grafana annotation.
	MarkerTargetGrafana = "grafana"
	// MarkerTargetDatadog is a Datadog change event.
	MarkerTargetDatadog = "datadog"
)

// Marker is one deploy or restore of one service in one environment.
type Marker struct {
	// Restore is true for a restore run, false for a deploy.
	Restore     bool      `json:"restore,omitempty"`
	Service     string    `json:"service"`
	Environment string    `json:"environment"`
	Version     string    `json:"version,omitempty"`
	JobID       string    `json:"job_id"`
	RunID       int64     `json:"run_id"`
	RunURL      string    `json:"run_url"`
	At          time.Time `json:"at"`
}

// Verb is "Restore" for a restore and "Deploy" for a deploy.
func (m Marker) Verb() string {
	if m.Restore {
		return "Restore"
	}
	return "Deploy"
}

// Title names the marker for people: "Deploy api 1.4.2 · run 45 · <run URL>",
// without the version when it is not known.
func (m Marker) Title() string {
	what := m.Verb() + " " + m.Service
	if m.Version != "" {
		what += " " + m.Version
	}
	return fmt.Sprintf("%s · run %d · %s", what, m.RunID, m.RunURL)
}

// MarkerRow is what the outbox row of a marker holds in its payload: the
// target, the marker and what the target needs. No secret value is stored,
// only the name of the secret.
type MarkerRow struct {
	Target string `json:"target"`
	Marker Marker `json:"marker"`
	// Account and Dashboard are set for MarkerTargetDashboard: the AWS account
	// of the run's environment and the dashboard's name.
	Account   string `json:"account,omitempty"`
	Dashboard string `json:"dashboard,omitempty"`
	// Coralogix is set for MarkerTargetCoralogix.
	Coralogix *spec.Coralogix `json:"coralogix,omitempty"`
	// Grafana is set for MarkerTargetGrafana.
	Grafana *spec.Grafana `json:"grafana,omitempty"`
	// Datadog is set for MarkerTargetDatadog.
	Datadog *spec.Datadog `json:"datadog,omitempty"`
}

// MarkerKind is the outbox kind of a row: marker:<target>:<service>, and for a
// dashboard marker:dashboard:<service>:<dashboard>. A run has at most one row
// per kind, so a marker is queued once however often it is asked for.
func MarkerKind(row MarkerRow) string {
	kind := KindMarkerPrefix + row.Target + ":" + row.Marker.Service
	if row.Target == MarkerTargetDashboard {
		kind += ":" + row.Dashboard
	}
	return kind
}

// IsMarkerKind says whether an outbox kind is a deploy marker.
func IsMarkerKind(kind string) bool { return strings.HasPrefix(kind, KindMarkerPrefix) }

// EnqueueMarker adds the row to the outbox in tx, due at now. The row's
// channel is the target. Queuing a row the run already has does nothing.
func EnqueueMarker(ctx context.Context, tx store.DBTX, row MarkerRow, now time.Time) error {
	payload, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("render marker: %w", err)
	}
	return store.EnqueueNotification(ctx, tx, store.Notification{
		RunID: row.Marker.RunID, Kind: MarkerKind(row), Channel: row.Target, Payload: payload, NextAttemptAt: now, CreatedAt: now,
	})
}

// MarkerSink sends markers of one target. Send returns nil when the marker
// arrived, and a *MarkerError otherwise.
type MarkerSink interface {
	Send(ctx context.Context, row MarkerRow) error
}

// MarkerError is a marker that did not arrive. Code is short and safe to
// store and show; Detail is the cause, for the log only, and never holds a
// secret value. Permanent means retrying cannot help.
type MarkerError struct {
	Code      string
	Detail    string
	Permanent bool
}

func (e *MarkerError) Error() string { return "marker: " + e.Code }

// DashboardAPI is the part of CloudWatch the dashboard markers use.
type DashboardAPI interface {
	GetDashboard(ctx context.Context, in *cloudwatch.GetDashboardInput, opts ...func(*cloudwatch.Options)) (*cloudwatch.GetDashboardOutput, error)
	PutDashboard(ctx context.Context, in *cloudwatch.PutDashboardInput, opts ...func(*cloudwatch.Options)) (*cloudwatch.PutDashboardOutput, error)
}
