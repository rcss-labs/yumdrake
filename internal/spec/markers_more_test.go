package spec

import (
	"strings"
	"testing"
)

// grafanaBlock is a notify.grafana block written under "notify:" by notifyJob.
const grafanaBlock = "  grafana:\n    url: \"https://grafana.example.com\"\n    secret: grafana_token\n    dashboard_uid: api-prod\n"

// datadogBlock is a notify.datadog block written under "notify:" by notifyJob.
const datadogBlock = "  datadog:\n    site: datadoghq.eu\n    secret: datadog_api_key\n"

// lineContaining is the 1-based line of the first line of text that contains fragment.
func lineContaining(text, fragment string) int {
	for i, line := range strings.Split(text, "\n") {
		if strings.Contains(line, fragment) {
			return i + 1
		}
	}
	return 0
}

func TestNotifyGrafanaIsParsed(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", notifyJob(grafanaBlock))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	// The mapping of the block starts at its first key, the url line.
	urlLine := lineContaining(string(notifyJob(grafanaBlock)), "url: \"https://grafana.example.com\"")
	want := Grafana{URL: "https://grafana.example.com", Secret: "grafana_token", DashboardUID: "api-prod", Line: urlLine} //nolint:gosec // a secret name, not a credential
	if job.Grafana == nil || *job.Grafana != want {
		t.Fatalf("grafana = %+v, want %+v", job.Grafana, want)
	}
}

func TestNotifyDatadogIsParsed(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", notifyJob(datadogBlock))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	siteLine := lineContaining(string(notifyJob(datadogBlock)), "site: datadoghq.eu")
	want := Datadog{Site: "datadoghq.eu", Secret: "datadog_api_key", Line: siteLine} //nolint:gosec // a secret name, not a credential
	if job.Datadog == nil || *job.Datadog != want {
		t.Fatalf("datadog = %+v, want %+v", job.Datadog, want)
	}
}

func TestNotifyGrafanaOrDatadogAloneIsEnough(t *testing.T) {
	cases := []struct{ name, block string }{
		{"grafana without dashboard_uid", "  grafana:\n    url: \"https://grafana.example.com\"\n    secret: grafana_token\n"},
		{"datadog", datadogBlock},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", notifyJob(tc.block))
			if len(problems) > 0 {
				t.Fatalf("problems: %v", problems)
			}
		})
	}
}

func TestNotifyGrafanaProblems(t *testing.T) {
	grafana := func(url, secret, extra string) string {
		return "  grafana:\n    url: \"" + url + "\"\n    secret: " + secret + "\n" + extra
	}
	cases := []struct{ name, block, fragment string }{
		{"missing url", "  grafana:\n    secret: grafana_token\n", `missing required field "url"`},
		{"http url", grafana("http://grafana.example.com", "grafana_token", ""), "notify.grafana.url must be an https address"},
		{"localhost url", grafana("https://localhost", "grafana_token", ""), "notify.grafana.url points at localhost"},
		{"url with a query", grafana("https://grafana.example.com/?orgId=1", "grafana_token", ""), "notify.grafana.url cannot have a query or fragment"},
		{"missing secret", "  grafana:\n    url: \"https://grafana.example.com\"\n", `missing required field "secret"`},
		{"bad secret name", grafana("https://grafana.example.com", "Bad-Name", ""), "notify.grafana.secret"},
		{"bad dashboard uid", grafana("https://grafana.example.com", "grafana_token", "    dashboard_uid: \"bad uid\"\n"),
			`notify.grafana.dashboard_uid "bad uid" is not a dashboard UID (letters, digits, - and _, at most 40 characters)`},
		{"41-character dashboard uid", grafana("https://grafana.example.com", "grafana_token", "    dashboard_uid: "+strings.Repeat("a", 41)+"\n"),
			`notify.grafana.dashboard_uid "` + strings.Repeat("a", 41) + `" is not a dashboard UID`},
		{"unknown field", grafana("https://grafana.example.com", "grafana_token", "    key: x\n"), `unknown field "key" in notify.grafana`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", notifyJob(tc.block))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestNotifyDatadogProblems(t *testing.T) {
	cases := []struct{ name, block, fragment string }{
		{"missing site", "  datadog:\n    secret: datadog_api_key\n", `missing required field "site"`},
		{"unknown site lists the sites", "  datadog:\n    site: datadoghq.io\n    secret: datadog_api_key\n",
			`notify.datadog.site "datadoghq.io" is not a Datadog site; the sites are datadoghq.com, us3.datadoghq.com, us5.datadoghq.com, datadoghq.eu, ap1.datadoghq.com, ap2.datadoghq.com, uk1.datadoghq.com, ddog-gov.com, us2.ddog-gov.com`},
		{"missing secret", "  datadog:\n    site: datadoghq.eu\n", `missing required field "secret"`},
		{"bad secret name", "  datadog:\n    site: datadoghq.eu\n    secret: Bad-Name\n", "notify.datadog.secret"},
		{"unknown field", "  datadog:\n    site: datadoghq.eu\n    secret: datadog_api_key\n    key: x\n", `unknown field "key" in notify.datadog`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", notifyJob(tc.block))
			expectProblem(t, problems, tc.fragment)
		})
	}
}
