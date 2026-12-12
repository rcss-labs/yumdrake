package metrics

// PromContentType is the Content-Type of the text exposition format.
const PromContentType = "text/plain; version=0.0.4; charset=utf-8"

// PromKind is the type of a metric family.
type PromKind string

const (
	PromGauge     PromKind = "gauge"
	PromCounter   PromKind = "counter"
	PromHistogram PromKind = "histogram"
)

// Label is one label name and value.
type Label struct{ Name, Value string }

// Series is one labelled value of a gauge or counter.
type Series struct {
	Labels []Label
	Value  float64
}

// Histogram holds one label set. Counts has one entry per bound plus a last
// one for +Inf, each the number in that bucket alone (not cumulative).
type Histogram struct {
	Labels []Label
	Bounds []float64
	Counts []uint64
	Sum    float64
}

// Family is one metric family as it is written.
type Family struct {
	Name, Help string
	Kind       PromKind
	Series     []Series    // gauge and counter
	Histograms []Histogram // histogram
}

// PromDef is one row of the catalogue (spec: 5). EMF names the CloudWatch
// metrics the family replaces.
type PromDef struct {
	Name, Help string
	Kind       PromKind
	EMF        []string
}

// PromCatalog is every family the orchestrator exposes, in the order written.
var PromCatalog = []PromDef{
	{"yumdrake_build_info", "Always 1; the version of this orchestrator.", PromGauge, nil},
	{"yumdrake_legs", "Legs waiting for a runner or in a runner's hands, by state.", PromGauge, []string{"QueueDepth"}},
	{"yumdrake_oldest_queued_leg_age_seconds", "How long the oldest queued leg has waited; 0 when none is queued.", PromGauge, []string{"OldestQueuedLegAge"}},
	{"yumdrake_runs", "Runs that have not finished, by state.", PromGauge, nil},
	{"yumdrake_runners_active", "Runners seen within the runner-gone time.", PromGauge, []string{"ActiveRunners"}},
	{"yumdrake_runner_slots", "Legs the active runners can execute at once.", PromGauge, nil},
	{"yumdrake_runner_slots_busy", "Slots the active runners report as busy.", PromGauge, nil},
	{"yumdrake_runner_utilization_ratio", "Legs queued or in flight divided by the active runners' slots; above 1 while legs wait, 1 when legs wait and no runner is active.", PromGauge, []string{"RunnerUtilization"}},
	{"yumdrake_notifications_pending", "Notifications waiting to be sent.", PromGauge, []string{"NotificationsPending"}},
	{"yumdrake_sync_age_seconds", "Age of the oldest last check among the inventory and the job sources that have been checked; absent when none has.", PromGauge, []string{"SyncAge"}},
	{"yumdrake_runs_finished_total", "Runs that reached a final state.", PromCounter, []string{"RunsFinished", "RunsFailed"}},
	{"yumdrake_run_duration_seconds", "Time from a run's start to its end, for runs that started.", PromHistogram, []string{"RunDuration"}},
	{"yumdrake_lease_expirations_total", "Leases that ran out before the runner finished or renewed.", PromCounter, []string{"ExpiredLeases"}},
	{"yumdrake_log_persistence_failures_total", "Log batches that could not be stored.", PromCounter, []string{"LogPersistenceFailures"}},
	{"yumdrake_aws_throttles_total", "Throttling answers AWS gave the orchestrator or a runner.", PromCounter, []string{"AWSThrottles"}},
	{"yumdrake_sync_failures_total", "Checks of the inventory or a job source that failed.", PromCounter, nil},
	{"yumdrake_notification_failures_total", "Notifications given up on.", PromCounter, []string{"NotificationFailures"}},
	{"yumdrake_audit_chain_lag_seconds", "How long the oldest audit event not yet in the hash chain has waited; 0 when none waits.", PromGauge, []string{"AuditChainLag"}},
	{"yumdrake_audit_stream_pending", "Audit events waiting to be delivered, by target.", PromGauge, []string{"AuditStreamPending"}},
	{"yumdrake_audit_stream_lag_seconds", "How long the oldest audit event waiting for a target has waited, by target; 0 when none waits.", PromGauge, []string{"AuditStreamLag"}},
}
