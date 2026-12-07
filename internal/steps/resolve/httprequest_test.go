package resolve_test

import (
	"context"
	"errors"
	"net/netip"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/hostrules"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

const statusPageARN = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/status_page_token-AbC123"

func httpRequestStep() spec.Step {
	return spec.Step{
		Name: "status-page", Use: "http-request", Group: "site",
		Method:       "POST",
		URL:          "https://{service}.example.com/api/maintenance?v={version}",
		Headers:      map[string]string{"X-Source": "yumdrake-{env}"},
		Body:         `{"state": "started", "service": "{service}", "version": "{version}", "last": "{steps.prev.result}"}`,
		ExpectStatus: 0,
		ExpectText:   `"ok":true`,
	}
}

// resolvingTo makes the plan's DNS check answer with the addresses.
func resolvingTo(h *frontendHarness, calls *atomic.Int32, addrs ...string) {
	h.deps.HTTPRequestLookup = func(_ context.Context, _ string) ([]netip.Addr, error) {
		calls.Add(1)
		var out []netip.Addr
		for _, a := range addrs {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
}

// planOf is the one step plan of the service "site".
func planOf(t *testing.T, m manifest.Manifest) manifest.StepPlan {
	t.Helper()
	steps := serviceOf(t, m, "site").Steps
	if len(steps) != 1 {
		t.Fatalf("the service has %d step plans, want 1", len(steps))
	}
	return steps[0]
}

func allowRules(t *testing.T, entries ...string) hostrules.Rules {
	t.Helper()
	rules, err := hostrules.Parse(entries)
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

func TestAnHTTPRequestPlanPinsWhatWillBeSent(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{httpRequestStep()})
	var calls atomic.Int32
	resolvingTo(h, &calls, "93.184.216.34")
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := planOf(t, m)
	if plan.Method != "POST" || plan.URL != "https://site.example.com/api/maintenance?v=1.2.3" {
		t.Errorf("method %q, url %q", plan.Method, plan.URL)
	}
	if !reflect.DeepEqual(plan.Headers, map[string]string{"X-Source": "yumdrake-prod-1"}) {
		t.Errorf("headers = %v", plan.Headers)
	}
	// Outputs stay as written, to be filled in when the leg starts.
	wantBody := `{"state": "started", "service": "site", "version": "1.2.3", "last": "{steps.prev.result}"}`
	if plan.Body != wantBody {
		t.Errorf("body = %q, want %q", plan.Body, wantBody)
	}
	if !reflect.DeepEqual(plan.FillIn, []string{"body"}) {
		t.Errorf("fill in = %v, want [body]", plan.FillIn)
	}
	if plan.ExpectStatus != 200 || plan.ExpectText != `"ok":true` {
		t.Errorf("expect status %d, text %q", plan.ExpectStatus, plan.ExpectText)
	}
	if calls.Load() != 1 {
		t.Errorf("the host was resolved %d times, want once", calls.Load())
	}
}

func TestAnHTTPRequestPlanShowsEverythingButSecretValues(t *testing.T) {
	step := httpRequestStep()
	step.ExpectStatus = 201
	step.Secrets = map[string]string{"Authorization": "status_page_token"}
	h, task := newFrontendHarness(t, []spec.Step{step})
	withSecrets(h, map[string]string{"status_page_token": statusPageARN})
	var calls atomic.Int32
	resolvingTo(h, &calls, "93.184.216.34")
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	c, ok := check(m, "site", "http request status-page")
	if !ok || c.Status != "passed" {
		t.Fatalf("check = %+v (%v)", c, ok)
	}
	for _, want := range []string{
		"POST https://site.example.com/api/maintenance",
		"X-Source: yumdrake-prod-1",
		"Authorization \u2190 secret status_page_token",
		`"state": "started"`,
		`expects status 201 and the text "ok":true`,
		"sent once; an unanswered request is never repeated",
		"cannot be restored",
	} {
		if !strings.Contains(c.Detail, want) {
			t.Errorf("the check does not show %q:\n%s", want, c.Detail)
		}
	}
	if strings.Contains(c.Detail, "v=1.2.3") {
		t.Errorf("the check shows the query of the URL:\n%s", c.Detail)
	}
	plan := planOf(t, m)
	wantSecrets := []manifest.PlannedSecret{{Env: "Authorization", Name: "status_page_token", ARN: statusPageARN}}
	if !reflect.DeepEqual(plan.Secrets, wantSecrets) {
		t.Errorf("plan secrets = %+v, want %+v", plan.Secrets, wantSecrets)
	}
	if plan.ExpectStatus != 201 {
		t.Errorf("expect status = %d", plan.ExpectStatus)
	}
}

func TestAnHTTPRequestPlanChecksItsSecretsLikeRunCode(t *testing.T) {
	envARN := strings.Replace(statusPageARN, refsAccount, account, 1)
	for _, tc := range []struct {
		name  string
		known map[string]string
		unset bool
		want  string
	}{
		{"not defined", map[string]string{}, false, `secret "status_page_token" is not defined in Admin, Secrets`},
		{"another account", map[string]string{"status_page_token": envARN}, false, `secret "status_page_token" is in account ` + account + `, but step "status-page" runs in Yumdrake's own account`},
		{"secrets account unset", map[string]string{"status_page_token": statusPageARN}, true, "the step uses secrets, but YUMDRAKE_SECRETS_ACCOUNT is not set on the runner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := httpRequestStep()
			step.Secrets = map[string]string{"Authorization": "status_page_token"}
			h, task := newFrontendHarness(t, []spec.Step{step})
			withSecrets(h, tc.known)
			if tc.unset {
				h.deps.SecretsAccount = ""
			}
			var calls atomic.Int32
			resolvingTo(h, &calls, "93.184.216.34")
			out, m := h.run(t, task)
			c, _ := check(m, "site", "secrets defined status-page")
			if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, tc.want) {
				t.Errorf("state %q, check %+v, want %q", out.State, c, tc.want)
			}
			if plan := planOf(t, m); len(plan.Secrets) != 0 || !plan.Unreadable {
				t.Errorf("plan = %+v", plan)
			}
		})
	}
}

func TestAnHTTPRequestPlanJudgesEveryAddressOfTheHost(t *testing.T) {
	const (
		forbidden = "the URL resolves to an address http-request may not call"
		private   = "the URL resolves to a private address; the operator can allow it with YUMDRAKE_HTTP_REQUEST_ALLOW"
	)
	for _, tc := range []struct {
		name  string
		addrs []string
		allow []string
		want  string // "" means the plan passes
	}{
		{"public", []string{"93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"}, nil, ""},
		{"private refused", []string{"10.1.2.3"}, nil, private},
		{"one private among public", []string{"93.184.216.34", "192.168.1.5"}, nil, private},
		{"private allowed by range", []string{"10.1.2.3"}, []string{"10.0.0.0/8"}, ""},
		{"private allowed by host name", []string{"10.1.2.3"}, []string{"site.example.com"}, ""},
		{"private outside the allowed range", []string{"172.16.0.9"}, []string{"10.0.0.0/8"}, private},
		{"loopback", []string{"127.0.0.1"}, nil, forbidden},
		{"loopback even when allowed", []string{"127.0.0.1"}, []string{"127.0.0.0/8", "site.example.com"}, forbidden},
		{"IPv4-mapped loopback", []string{"::ffff:127.0.0.1"}, nil, forbidden},
		{"IPv4-mapped loopback even when allowed", []string{"::ffff:127.0.0.1"}, []string{"127.0.0.0/8", "::ffff:7f00:1"}, forbidden},
		{"metadata address", []string{"169.254.169.254"}, []string{"169.254.0.0/16"}, forbidden},
		{"forbidden among allowed private", []string{"10.1.2.3", "127.0.0.1"}, []string{"10.0.0.0/8"}, forbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newFrontendHarness(t, []spec.Step{httpRequestStep()})
			var calls atomic.Int32
			resolvingTo(h, &calls, tc.addrs...)
			h.deps.HTTPRequestAllow = allowRules(t, tc.allow...)
			out, m := h.run(t, task)
			c, ok := check(m, "site", "request address status-page")
			if !ok {
				t.Fatal("no address check")
			}
			if tc.want == "" {
				if out.State != "succeeded" || c.Status != "passed" {
					t.Errorf("state %q, check %+v, want a pass", out.State, c)
				}
				return
			}
			if out.State != "failed" || c.Status != "failed" || c.Detail != tc.want {
				t.Errorf("state %q, check %+v, want %q", out.State, c, tc.want)
			}
			if plan := planOf(t, m); !plan.Unreadable {
				t.Error("the step plan is not marked unreadable")
			}
		})
	}
}

func TestAnHTTPRequestPlanSaysWhenTheHostDoesNotResolve(t *testing.T) {
	for name, lookup := range map[string]func(context.Context, string) ([]netip.Addr, error){
		"error": func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("no such host") },
		"empty": func(context.Context, string) ([]netip.Addr, error) { return nil, nil },
	} {
		t.Run(name, func(t *testing.T) {
			h, task := newFrontendHarness(t, []spec.Step{httpRequestStep()})
			h.deps.HTTPRequestLookup = lookup
			out, m := h.run(t, task)
			c, _ := check(m, "site", "request address status-page")
			if out.State != "failed" || c.Status != "failed" || c.Detail != "could not resolve site.example.com" {
				t.Errorf("state %q, check %+v", out.State, c)
			}
		})
	}
}

func TestAnHTTPRequestToALiteralAddressIsJudgedWithoutALookup(t *testing.T) {
	step := httpRequestStep()
	step.URL = "http://[::ffff:127.0.0.1]:8080/hook"
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.deps.HTTPRequestLookup = func(context.Context, string) ([]netip.Addr, error) {
		t.Error("a literal address was looked up")
		return nil, nil
	}
	out, m := h.run(t, task)
	// The address is judged as written, before any lookup: either the spec's
	// check of the filled-in URL or the address check refuses it.
	refused := false
	for _, c := range m.Checks {
		if c.Service == "site" && c.Status == "failed" &&
			(c.Detail == "the URL resolves to an address http-request may not call" || strings.Contains(c.Detail, "url points at ")) {
			refused = true
		}
	}
	if out.State != "failed" || !refused {
		t.Errorf("state %q, checks %+v", out.State, m.Checks)
	}
}

func TestAnHTTPRequestHeaderValueWithALineBreakFailsThePlan(t *testing.T) {
	step := httpRequestStep()
	step.Headers = map[string]string{"X-Source": "{input.who}"}
	h, task := newFrontendHarness(t, []spec.Step{step})
	var calls atomic.Int32
	resolvingTo(h, &calls, "93.184.216.34")
	task.Run.Inputs = []byte(`{"who":"ann\r\nX-Evil: 1"}`)
	out, m := h.run(t, task)
	c, _ := check(m, "site", "placeholders status-page")
	if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "X-Source") {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}
