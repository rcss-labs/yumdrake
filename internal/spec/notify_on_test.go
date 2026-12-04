package spec

import (
	"strings"
	"testing"
)

// notifyJob is a valid job whose notify block is block (written with its own
// indentation under "notify:").
func notifyJob(block string) []byte {
	job := jobYAML(siteGroup, "  - {name: a, use: verify, group: site, url: \"https://x.example.com\"}\n")
	return []byte(strings.Replace(job, "groups:\n", "notify:\n"+block+"groups:\n", 1))
}

func TestNotifyParsesOnAndWebhook(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", notifyJob(`  slack: "#deployments"
  on: [failed, needs_reconciliation]
  webhook:
    url: "https://hooks.example.com/yumdrake"
    secret: deploy_hook_key
`))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if job.SlackChannel != "#deployments" || len(job.NotifyOn) != 2 || job.NotifyOn[0] != "failed" || job.NotifyOn[1] != "needs_reconciliation" {
		t.Errorf("slack %q on %v", job.SlackChannel, job.NotifyOn)
	}
	if job.Webhook == nil || job.Webhook.URL != "https://hooks.example.com/yumdrake" || job.Webhook.Secret != "deploy_hook_key" || job.Webhook.Line == 0 {
		t.Errorf("webhook = %+v", job.Webhook)
	}
}

func TestNotifyWithOnlyAWebhookIsAllowedAndSecretIsOptional(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", notifyJob("  webhook:\n    url: \"https://hooks.example.com/y\"\n"))
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if job.SlackChannel != "" || job.Webhook == nil || job.Webhook.Secret != "" || job.NotifyOn != nil {
		t.Errorf("job = %+v %+v", job.SlackChannel, job.Webhook)
	}
}

func TestNotifyAllowsFiltersByOnAndSendsEverythingWithoutIt(t *testing.T) {
	all := Job{}
	if !all.NotifyAllows("failed") || !all.NotifyAllows("started") {
		t.Error("a job without on sends every event")
	}
	some := Job{NotifyOn: []string{"failed"}}
	if !some.NotifyAllows("failed") || some.NotifyAllows("succeeded") || some.NotifyAllows("started") {
		t.Error("on lists the events that are sent")
	}
}

func TestNotifyRefusals(t *testing.T) {
	long := "https://hooks.example.com/" + strings.Repeat("a", 480)
	cases := []struct{ name, block, fragment string }{
		{"neither slack nor webhook", "  on: [failed]\n", "notify needs slack or webhook"},
		{"empty on", "  slack: \"#d\"\n  on: []\n", "on needs at least one event"},
		{"unknown event lists the valid ones", "  slack: \"#d\"\n  on: [exploded]\n", `on has the unknown event "exploded"; the events are approval_requested, approved, rejected, approval_expired, started, succeeded, partially_succeeded, failed, cancelled, needs_reconciliation, schedule_refused`},
		{"event twice", "  slack: \"#d\"\n  on: [failed, failed]\n", `on lists "failed" more than once`},
		{"on is not a list", "  slack: \"#d\"\n  on: failed\n", "on"},
		{"http url", "  webhook:\n    url: \"http://hooks.example.com/y\"\n", "webhook.url must be an https address"},
		// {steps.<step>.<name>} is a placeholder of step fields only: notify is not a template.
		{"output in on", "  slack: \"#d\"\n  on: [\"{steps.build.bundle}\"]\n", `on has the unknown event`},
		{"output in the url", "  webhook:\n    url: \"https://hooks.example.com/{steps.build.bundle}\"\n", "webhook.url cannot use placeholders"},
		{"output in the secret", "  webhook:\n    url: \"https://hooks.example.com/y\"\n    secret: \"{steps.build.bundle}\"\n", "secret"},
		{"placeholder", "  webhook:\n    url: \"https://{env}.example.com/y\"\n", "webhook.url cannot use placeholders"},
		{"user info", "  webhook:\n    url: \"https://user:pw@hooks.example.com/y\"\n", "webhook.url cannot carry a user name or password"},
		{"too long", "  webhook:\n    url: \"" + long + "\"\n", "webhook.url is 506 characters, at most 500 are allowed"},
		{"loopback address", "  webhook:\n    url: \"https://127.0.0.1/y\"\n", "webhook.url points at a loopback address"},
		{"private 10/8", "  webhook:\n    url: \"https://10.0.0.5/y\"\n", "webhook.url points at a private address"},
		{"private 172.16/12", "  webhook:\n    url: \"https://172.20.1.1/y\"\n", "webhook.url points at a private address"},
		{"private 192.168/16", "  webhook:\n    url: \"https://192.168.1.1/y\"\n", "webhook.url points at a private address"},
		{"shared 100.64/10", "  webhook:\n    url: \"https://100.64.0.1/y\"\n", "webhook.url points at a private address"},
		{"private fc00::/7", "  webhook:\n    url: \"https://[fd12::1]/y\"\n", "webhook.url points at a private address"},
		{"metadata address", "  webhook:\n    url: \"https://169.254.169.254/y\"\n", "webhook.url points at a link-local address"},
		{"localhost", "  webhook:\n    url: \"https://localhost/y\"\n", "webhook.url points at localhost"},
		{"no host", "  webhook:\n    url: \"https:///y\"\n", "webhook.url"},
		{"missing url", "  webhook:\n    secret: k\n", `missing required field "url"`},
		{"bad secret name", "  webhook:\n    url: \"https://hooks.example.com/y\"\n    secret: \"Bad-Name\"\n", "webhook.secret"},
		{"unknown key", "  webhook:\n    url: \"https://hooks.example.com/y\"\n    method: PUT\n", `unknown field "method" in notify.webhook`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", notifyJob(tc.block))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestNotifyFieldsAreKnown(t *testing.T) {
	have := map[string]bool{}
	for _, path := range KnownFields("Job") {
		have[path] = true
	}
	for _, want := range []string{"notify.slack", "notify.on", "notify.webhook", "notify.webhook.url", "notify.webhook.secret"} {
		if !have[want] {
			t.Errorf("KnownFields(Job) lacks %q", want)
		}
	}
}
