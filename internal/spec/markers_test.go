package spec

import (
	"strings"
	"testing"
)

// coralogixBlock is a notify.coralogix block written under "notify:" by notifyJob.
const coralogixBlock = "  coralogix:\n    region: eu2\n    secret: coralogix_key\n    application: shop\n"

func TestNotifyCoralogixIsParsed(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", notifyJob(coralogixBlock))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	// The mapping of the block starts at its first key, the region line.
	regionLine := 0
	for i, text := range strings.Split(string(notifyJob(coralogixBlock)), "\n") {
		if strings.Contains(text, "region: eu2") {
			regionLine = i + 1
		}
	}
	want := Coralogix{Region: "eu2", Secret: "coralogix_key", Application: "shop", Line: regionLine} //nolint:gosec // a secret name, not a credential
	if job.Coralogix == nil || *job.Coralogix != want {
		t.Fatalf("coralogix = %+v, want %+v", job.Coralogix, want)
	}
}

func TestNotifyCoralogixAloneIsEnough(t *testing.T) {
	_, problems := ParseJob("jobs/frontend.yaml", notifyJob("  coralogix:\n    region: us1\n    secret: coralogix_key\n"))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
}

func TestNotifyNeedsATarget(t *testing.T) {
	_, problems := ParseJob("jobs/frontend.yaml", notifyJob("  on: [failed]\n"))
	expectProblem(t, problems, "notify needs slack, webhook, coralogix, grafana or datadog")
}

func TestNotifyCoralogixProblems(t *testing.T) {
	cases := []struct{ name, block, fragment string }{
		{"missing region", "  coralogix:\n    secret: coralogix_key\n", `missing required field "region"`},
		{"region not a Coralogix region", "  coralogix:\n    region: eu9\n    secret: coralogix_key\n",
			`notify.coralogix.region "eu9" is not a Coralogix region; the regions are us1, us2, us3, eu1, eu2, ap1, ap2, ap3`},
		{"missing secret", "  coralogix:\n    region: eu2\n", `missing required field "secret"`},
		{"secret name not valid", "  coralogix:\n    region: eu2\n    secret: Bad-Name\n", "notify.coralogix.secret"},
		{"application too long", "  coralogix:\n    region: eu2\n    secret: coralogix_key\n    application: " + strings.Repeat("a", 101) + "\n",
			"notify.coralogix.application is 101 characters, at most 100 are allowed"},
		{"unknown field", "  coralogix:\n    region: eu2\n    secret: coralogix_key\n    key: x\n", `unknown field "key" in notify.coralogix`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", notifyJob(tc.block))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestCloudWatchDashboardsAreParsed(t *testing.T) {
	service, problems := ParseService("services/site.yaml", serviceWithBlockFor("site",
		"    cloudwatch_dashboards:\n      - orders-prod\n      - checkout_v2\n"))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	got := service.Environments["dev-1"].CloudWatchDashboards
	if len(got) != 2 || got[0] != "orders-prod" || got[1] != "checkout_v2" {
		t.Fatalf("cloudwatch_dashboards = %v", got)
	}
}

func TestCloudWatchDashboardsProblems(t *testing.T) {
	names := func(count int) string {
		var block strings.Builder
		block.WriteString("    cloudwatch_dashboards:\n")
		for i := range count {
			block.WriteString("      - dash" + string(rune('a'+i)) + "\n")
		}
		return block.String()
	}
	cases := []struct{ name, block, fragment string }{
		{"empty list", "    cloudwatch_dashboards: []\n", "cloudwatch_dashboards needs at least one dashboard"},
		{"eleven names", names(11), "cloudwatch_dashboards has 11 entries, at most 10 are allowed"},
		{"name with a space", "    cloudwatch_dashboards:\n      - \"bad name\"\n", `cloudwatch_dashboards entry "bad name" is not a dashboard name`},
		{"repeated name", "    cloudwatch_dashboards:\n      - orders\n      - orders\n", `cloudwatch_dashboards lists "orders" more than once`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseService("services/site.yaml", serviceWithBlockFor("site", tc.block))
			expectProblem(t, problems, tc.fragment)
		})
	}
}
