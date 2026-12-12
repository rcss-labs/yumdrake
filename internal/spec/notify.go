package spec

import (
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/safenet"
)

// NotifyEvents are the run events a job's notification sends, by the names
// notify.on uses. Approval events follow the approval flow; started is the
// moment the run begins; the next five are the ways a run ends; schedule_refused
// says a schedule was due but its run could not start (Slack only: there is no
// run to send to a webhook).
var NotifyEvents = []string{
	"approval_requested", "approved", "rejected", "approval_expired",
	"started",
	"succeeded", "partially_succeeded", "failed", "cancelled", "needs_reconciliation",
	"schedule_refused",
}

// MaxWebhookURLLength is the longest notify.webhook.url.
const MaxWebhookURLLength = 500

// Webhook is the notify.webhook block: where run events are sent as JSON, and
// optionally the name of the stored secret that signs them.
type Webhook struct {
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"`
	Line   int    `json:"line,omitempty"`
}

// NotifyAllows says whether the job sends the event: every event when the job
// has no notify.on, else only the listed ones.
func (j Job) NotifyAllows(event string) bool {
	return len(j.NotifyOn) == 0 || slices.Contains(j.NotifyOn, event)
}

// WebhookURLProblem says what is wrong with a webhook address, or "". It is
// the rule checked when the files are read; the address a name resolves to is
// checked again when the event is sent.
func WebhookURLProblem(raw string) string {
	switch {
	case len(raw) > MaxWebhookURLLength:
		return "is " + strconv.Itoa(len(raw)) + " characters, at most " + strconv.Itoa(MaxWebhookURLLength) + " are allowed"
	case strings.ContainsAny(raw, "{}"):
		return "cannot use placeholders"
	}
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return "is not a valid address"
	case u.Scheme != "https":
		return "must be an https address"
	case u.User != nil:
		return "cannot carry a user name or password"
	case u.Hostname() == "":
		return "has no host"
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return "points at localhost"
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if why := safenet.ForbiddenAddress(addr, false); why != "" {
			return "points at " + why
		}
		if safenet.PrivateAddress(addr) {
			return "points at a private address (reach a private network by a host name the operator allows)"
		}
	}
	return ""
}

// CoralogixRegions are the Coralogix regions notify.coralogix.region accepts.
// The tags API of each is https://api.<region>.coralogix.com.
var CoralogixRegions = []string{"us1", "us2", "us3", "eu1", "eu2", "ap1", "ap2", "ap3"}

// MaxCoralogixApplicationLength is the longest notify.coralogix.application.
const MaxCoralogixApplicationLength = 100

// Coralogix is the notify.coralogix block: the region of the Coralogix
// account, the name of the stored secret that holds its API key, and the
// application name the tags are put on ("" means the run's environment).
type Coralogix struct {
	Region      string `json:"region"`
	Secret      string `json:"secret"`
	Application string `json:"application,omitempty"`
	Line        int    `json:"line,omitempty"`
}

// CoralogixAPIBase is the base address of the Coralogix management API of a
// region in CoralogixRegions.
func CoralogixAPIBase(region string) string {
	return "https://api." + region + ".coralogix.com"
}

// MaxGrafanaDashboardUIDLength is the longest notify.grafana.dashboard_uid;
// Grafana's own limit on a dashboard UID.
const MaxGrafanaDashboardUIDLength = 40

// Grafana is the notify.grafana block: the base address of the Grafana
// instance (the rules of a webhook address, with no query or fragment), the
// name of the stored secret that holds a service account token, and the UID of
// the dashboard the annotations go on ("" means an organization annotation,
// which every dashboard can show).
type Grafana struct {
	URL          string `json:"url"`
	Secret       string `json:"secret"`
	DashboardUID string `json:"dashboard_uid,omitempty"`
	Line         int    `json:"line,omitempty"`
}

// GrafanaAnnotationsPath is the Grafana HTTP API path that creates an annotation.
const GrafanaAnnotationsPath = "/api/annotations"

// DatadogSites are the Datadog sites notify.datadog.site accepts, written as
// the site's domain: datadoghq.eu for app.datadoghq.eu, and so on.
var DatadogSites = []string{
	"datadoghq.com", "us3.datadoghq.com", "us5.datadoghq.com", "datadoghq.eu",
	"ap1.datadoghq.com", "ap2.datadoghq.com", "uk1.datadoghq.com", "ddog-gov.com", "us2.ddog-gov.com",
}

// Datadog is the notify.datadog block: the Datadog site of the account and the
// name of the stored secret that holds its API key.
type Datadog struct {
	Site   string `json:"site"`
	Secret string `json:"secret"`
	Line   int    `json:"line,omitempty"`
}

// DatadogEventsPath is the path of the Datadog v2 events intake.
const DatadogEventsPath = "/api/v2/events"

// DatadogIntakeBase is the base address of the events intake of a site in
// DatadogSites: https://event-management-intake.<site>.
func DatadogIntakeBase(site string) string {
	return "https://event-management-intake." + site
}
