package resolve_test

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	ebtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// fakeRule is one EventBridge rule of the fake.
type fakeRule struct {
	bus, name, state, schedule, pattern, managedBy string
	tags                                           map[string]string
}

// fakeEvents answers ListRules in pages of two, per bus, and ListTagsForResource
// by ARN. denied names the action that answers AccessDenied.
type fakeEvents struct {
	mu     sync.Mutex
	rules  []fakeRule
	calls  []string
	denied string
}

func ruleARN(bus, name string) string {
	if bus == "" || bus == "default" {
		return "arn:aws:events:eu-central-1:111111111111:rule/" + name
	}
	return "arn:aws:events:eu-central-1:111111111111:rule/" + bus + "/" + name
}

func (f *fakeEvents) answer(action string, args ...any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, action+fmt.Sprint(args...))
	if f.denied == action {
		return &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "arn:aws:iam::1:role/secret is not authorized"}
	}
	return nil
}

func (f *fakeEvents) ListRules(_ context.Context, in *eventbridge.ListRulesInput, _ ...func(*eventbridge.Options)) (*eventbridge.ListRulesOutput, error) {
	if err := f.answer("events:ListRules", " bus=", aws.ToString(in.EventBusName)); err != nil {
		return nil, err
	}
	bus := aws.ToString(in.EventBusName)
	if bus == "" {
		bus = "default"
	}
	var onBus []fakeRule
	for _, rule := range f.rules {
		ruleBus := rule.bus
		if ruleBus == "" {
			ruleBus = "default"
		}
		if ruleBus == bus {
			onBus = append(onBus, rule)
		}
	}
	sort.Slice(onBus, func(i, j int) bool { return onBus[i].name < onBus[j].name })
	start := 0
	if in.NextToken != nil {
		_, _ = fmt.Sscanf(*in.NextToken, "%d", &start)
	}
	end := min(start+2, len(onBus))
	out := &eventbridge.ListRulesOutput{}
	for _, rule := range onBus[start:end] {
		item := ebtypes.Rule{
			Name: aws.String(rule.name), Arn: aws.String(ruleARN(rule.bus, rule.name)), EventBusName: aws.String(bus),
			State: ebtypes.RuleState(rule.state),
		}
		if rule.schedule != "" {
			item.ScheduleExpression = aws.String(rule.schedule)
		}
		if rule.pattern != "" {
			item.EventPattern = aws.String(rule.pattern)
		}
		if rule.managedBy != "" {
			item.ManagedBy = aws.String(rule.managedBy)
		}
		out.Rules = append(out.Rules, item)
	}
	if end < len(onBus) {
		out.NextToken = aws.String(fmt.Sprint(end))
	}
	return out, nil
}

func (f *fakeEvents) ListTagsForResource(_ context.Context, in *eventbridge.ListTagsForResourceInput, _ ...func(*eventbridge.Options)) (*eventbridge.ListTagsForResourceOutput, error) {
	if err := f.answer("events:ListTagsForResource"); err != nil {
		return nil, err
	}
	out := &eventbridge.ListTagsForResourceOutput{}
	for _, rule := range f.rules {
		if ruleARN(rule.bus, rule.name) == aws.ToString(in.ResourceARN) {
			for k, v := range rule.tags {
				out.Tags = append(out.Tags, ebtypes.Tag{Key: aws.String(k), Value: aws.String(v)})
			}
			return out, nil
		}
	}
	return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "gone"}
}

func (f *fakeEvents) DescribeRule(context.Context, *eventbridge.DescribeRuleInput, ...func(*eventbridge.Options)) (*eventbridge.DescribeRuleOutput, error) {
	_ = f.answer("events:DescribeRule")
	return &eventbridge.DescribeRuleOutput{}, nil
}
func (f *fakeEvents) DisableRule(context.Context, *eventbridge.DisableRuleInput, ...func(*eventbridge.Options)) (*eventbridge.DisableRuleOutput, error) {
	_ = f.answer("events:DisableRule")
	return &eventbridge.DisableRuleOutput{}, nil
}
func (f *fakeEvents) EnableRule(context.Context, *eventbridge.EnableRuleInput, ...func(*eventbridge.Options)) (*eventbridge.EnableRuleOutput, error) {
	_ = f.answer("events:EnableRule")
	return &eventbridge.EnableRuleOutput{}, nil
}
func (f *fakeEvents) TagResource(context.Context, *eventbridge.TagResourceInput, ...func(*eventbridge.Options)) (*eventbridge.TagResourceOutput, error) {
	_ = f.answer("events:TagResource")
	return &eventbridge.TagResourceOutput{}, nil
}
func (f *fakeEvents) UntagResource(context.Context, *eventbridge.UntagResourceInput, ...func(*eventbridge.Options)) (*eventbridge.UntagResourceOutput, error) {
	_ = f.answer("events:UntagResource")
	return &eventbridge.UntagResourceOutput{}, nil
}

func (f *fakeEvents) add(name, state string, tags map[string]string) *fakeRule {
	f.rules = append(f.rules, fakeRule{name: name, state: state, tags: tags, schedule: "cron(0 2 * * ? *)"})
	return &f.rules[len(f.rules)-1]
}

func nightlyTags(extra ...string) map[string]string {
	tags := map[string]string{"Role": "nightly-jobs"}
	for i := 0; i+1 < len(extra); i += 2 {
		tags[extra[i]] = extra[i+1]
	}
	return tags
}

type eventsHarness struct {
	*harness
	events *fakeEvents
}

// newEventsHarness runs the resolve leg for a service "cron" in prod-1 that has
// an events block (on bus when it is not empty), and one "lonely" without it.
func newEventsHarness(t *testing.T, bus string, steps []spec.Step) (*eventsHarness, queue.Claimed) {
	t.Helper()
	h := newHarness()
	fe := &fakeEvents{}
	var regions []string
	h.deps.AWS = func(_ context.Context, _, region, _ string) (aws.Config, error) {
		regions = append(regions, region)
		return aws.Config{Region: region}, nil
	}
	h.deps.Clients = func(aws.Config) resolve.Clients {
		return resolve.Clients{ECS: h.aws, ECR: h.aws, S3: h.aws, STS: h.aws, Scaling: h.aws, Events: fe}
	}
	inv := inventory()
	inv.Services["cron"] = spec.Service{Name: "cron", Environments: map[string]spec.ServiceEnv{"prod-1": {
		Events: &spec.TagSelector{Region: taggedRegion, Tags: map[string]string{"Role": "nightly-jobs"}, Bus: bus},
	}}}
	inv.Services["lonely"] = spec.Service{Name: "lonely", Environments: map[string]spec.ServiceEnv{"prod-1": {}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	task := claimed(t, "prod", engine.Selection{"box": {Services: map[string]string{"cron": "", "lonely": ""}}})
	task.Run.JobSnapshot = mustJSON(t, spec.Job{
		ID: testJobID, Groups: []spec.Group{{ID: "box", Services: []string{"cron", "lonely"}}}, Steps: steps,
	})
	t.Cleanup(func() {
		for _, got := range regions {
			if got != taggedRegion && got != "" {
				t.Errorf("credential asked for region %q, want only %q", got, taggedRegion)
			}
		}
	})
	return &eventsHarness{harness: h, events: fe}, task
}

func eventsStep(do string) spec.Step {
	return spec.Step{Name: "box", Use: "events-rule", Do: do, Group: "box"}
}

func TestEventsRulePlanListsTheMatchingRulesAndLeavesManagedOnesOut(t *testing.T) {
	h, task := newEventsHarness(t, "", []spec.Step{eventsStep("disable")})
	h.events.add("nightly-c", "DISABLED", nightlyTags())
	h.events.add("nightly-a", "ENABLED", nightlyTags("Env", "prod"))
	b := h.events.add("nightly-b", "ENABLED", nightlyTags("yumdrake:resume", "7"))
	b.schedule, b.pattern = "", `{"source":["app"]}`
	h.events.add("other", "ENABLED", map[string]string{"Role": "other"})
	h.events.add("untagged", "ENABLED", nil)
	managed := h.events.add("managed-rule", "ENABLED", nightlyTags())
	managed.managedBy = "events.amazonaws.com"
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	cron := serviceOf(t, m, "cron")
	if len(cron.Steps) != 1 {
		t.Fatalf("steps = %+v", cron.Steps)
	}
	plan := cron.Steps[0]
	var names []string
	for _, rule := range plan.Rules {
		names = append(names, rule.Name+":"+rule.State+":"+rule.Schedule+":"+fmt.Sprint(rule.Resume))
	}
	want := "[nightly-a:ENABLED:cron(0 2 * * ? *):false nightly-b:ENABLED::true nightly-c:DISABLED:cron(0 2 * * ? *):false]"
	if plan.Use != "events-rule" || plan.Do != "disable" || plan.Region != taggedRegion || plan.Tags["Role"] != "nightly-jobs" || fmt.Sprint(names) != want {
		t.Errorf("plan = %+v\nrules = %v", plan, names)
	}
	if plan.Bus != "default" {
		t.Errorf("bus = %q, want default", plan.Bus)
	}
	if fmt.Sprint(plan.ManagedRules) != "[managed-rule]" {
		t.Errorf("managed = %v, want only the managed rule that matches the tags", plan.ManagedRules)
	}
	if c, ok := check(m, "cron", "rules found box"); !ok || c.Status != "passed" || !strings.Contains(c.Detail, "3 rules") {
		t.Errorf("rules found = %+v, %v", c, ok)
	}
	if lonely := serviceOf(t, m, "lonely"); len(lonely.Steps) != 0 {
		t.Errorf("a service without the block got a plan: %+v", lonely.Steps)
	}
}

func TestEventsRulePlanNamesTheCustomBusAndIgnoresTheDefaultOne(t *testing.T) {
	h, task := newEventsHarness(t, "custom-bus", []spec.Step{eventsStep("disable")})
	h.events.rules = append(h.events.rules,
		fakeRule{bus: "custom-bus", name: "on-custom", state: "ENABLED", tags: nightlyTags()},
		fakeRule{name: "on-default", state: "ENABLED", tags: nightlyTags()},
	)
	_, m := h.run(t, task)
	plan := serviceOf(t, m, "cron").Steps[0]
	if plan.Bus != "custom-bus" || len(plan.Rules) != 1 || plan.Rules[0].Name != "on-custom" {
		t.Errorf("plan = %+v", plan)
	}
	for _, call := range h.events.calls {
		if strings.HasPrefix(call, "events:ListRules") && call != "events:ListRules bus=custom-bus" {
			t.Errorf("ListRules did not name the bus: %q", call)
		}
	}
}

func TestEventsRulePlanChecks(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(h *eventsHarness)
		checkName string
		status    string
		detail    string
	}{
		{"none", func(h *eventsHarness) { h.events.add("other", "ENABLED", map[string]string{"Role": "other"}) },
			"rules found box", "failed", "no rule on bus default in eu-central-1 has the tags Role=nightly-jobs"},
		{"only managed ones", func(h *eventsHarness) {
			h.events.add("m", "ENABLED", nightlyTags()).managedBy = "events.amazonaws.com"
		}, "rules found box", "failed", "1 rule on bus default in eu-central-1 matched the tags Role=nightly-jobs but every one was left alone: m (managed by an AWS service)"},
		{"only a rule in another state", func(h *eventsHarness) {
			h.events.add("t", cloudTrailState, nightlyTags())
		}, "rules found box", "failed", "t (state " + cloudTrailState + ": its state cannot be put back by enabling it)"},
		{"51", func(h *eventsHarness) {
			for i := 0; i < 51; i++ {
				h.events.add(fmt.Sprintf("rule-%03d", i), "ENABLED", nightlyTags())
			}
		}, "rule limit box", "failed", "51 rules match, at most 50 are allowed"},
		{"50", func(h *eventsHarness) {
			for i := 0; i < 50; i++ {
				h.events.add(fmt.Sprintf("rule-%03d", i), "ENABLED", nightlyTags())
			}
		}, "rule limit box", "passed", ""},
		{"list denied", func(h *eventsHarness) { h.events.denied = "events:ListRules" },
			"rules found box", "failed", "events:ListRules failed: AccessDeniedException"},
		{"tags denied", func(h *eventsHarness) {
			h.events.add("a", "ENABLED", nightlyTags())
			h.events.denied = "events:ListTagsForResource"
		}, "rules found box", "failed", "events:ListTagsForResource failed: AccessDeniedException"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newEventsHarness(t, "", []spec.Step{eventsStep("enable")})
			tc.setup(h)
			_, m := h.run(t, task)
			c, ok := check(m, "cron", tc.checkName)
			if !ok {
				t.Fatalf("no check %q in %+v", tc.checkName, m.Checks)
			}
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) {
				t.Errorf("check = %+v, want %s containing %q", c, tc.status, tc.detail)
			}
			if strings.Contains(c.Detail, "secret") || strings.Contains(h.env.text(), "role/secret") {
				t.Errorf("the AWS message leaked: %q / %s", c.Detail, h.env.text())
			}
		})
	}
}

func TestEventsRuleIdentityIgnoresStateButNotTheNames(t *testing.T) {
	rules := func(state string, names ...string) manifest.Manifest {
		var pinned []manifest.PinnedRule
		for _, name := range names {
			pinned = append(pinned, manifest.PinnedRule{Name: name, State: state, Schedule: "rate(1 day)", Resume: state == "DISABLED"})
		}
		return manifest.Manifest{Services: []manifest.Service{{Name: "cron", Steps: []manifest.StepPlan{{Name: "s", Use: "events-rule", Do: "enable", Bus: "default", Rules: pinned}}}}}
	}
	a, b, c := rules("ENABLED", "x", "y"), rules("DISABLED", "x", "y"), rules("ENABLED", "x", "z")
	d := rules("ENABLED", "x", "y")
	d.Services[0].Steps[0].UnsupportedRules = []manifest.UnsupportedRule{{Name: "trail", State: "SOMETHING"}}
	d.Services[0].Steps[0].ManagedRules = []string{"managed"}
	if manifest.Identity(a) != manifest.Identity(d) {
		t.Error("the rules left alone are shown, not approved: they must not change the identity")
	}
	if manifest.Identity(a) != manifest.Identity(b) {
		t.Error("a rule that changed state since planning must not void the approval")
	}
	if manifest.Identity(a) == manifest.Identity(c) {
		t.Error("another set of rule names must change the identity")
	}
}

const cloudTrailState = "ENABLED_WITH_ALL_CLOUDTRAIL_MANAGEMENT_EVENTS"

func TestEventsRulePlanLeavesRulesInOtherStatesAlone(t *testing.T) {
	h, task := newEventsHarness(t, "", []spec.Step{eventsStep("disable")})
	h.events.add("plain", "ENABLED", nightlyTags())
	h.events.add("trail", cloudTrailState, nightlyTags("yumdrake:resume", "7"))
	h.events.add("future", "SOMETHING_NEW", nightlyTags())
	_, m := h.run(t, task)
	plan := serviceOf(t, m, "cron").Steps[0]
	if len(plan.Rules) != 1 || plan.Rules[0].Name != "plain" {
		t.Fatalf("rules = %+v", plan.Rules)
	}
	if fmt.Sprint(plan.UnsupportedRules) != "[{future SOMETHING_NEW} {trail "+cloudTrailState+"}]" {
		t.Errorf("unsupported = %v", plan.UnsupportedRules)
	}
	c, _ := check(m, "cron", "rules found box")
	if !strings.Contains(c.Detail, "its state cannot be put back by enabling it: future, trail") {
		t.Errorf("check = %+v", c)
	}
}

func TestEventsRulePlanOnAPartnerBus(t *testing.T) {
	const bus = "aws.partner/example.com/1234/my-bus"
	h, task := newEventsHarness(t, bus, []spec.Step{eventsStep("disable")})
	h.events.rules = append(h.events.rules, fakeRule{bus: bus, name: "on-partner", state: "ENABLED", tags: nightlyTags()})
	_, m := h.run(t, task)
	plan := serviceOf(t, m, "cron").Steps[0]
	if plan.Bus != bus || len(plan.Rules) != 1 || plan.Rules[0].ARN != "arn:aws:events:eu-central-1:111111111111:rule/"+bus+"/on-partner" {
		t.Errorf("plan = %+v", plan)
	}
}

// A service the step's when skips gets no plan and no listing of its rules.
func TestEventsRuleSkippedByWhenReadsNoRules(t *testing.T) {
	step := eventsStep("disable")
	step.When = `{label} == "dev"`
	h, task := newEventsHarness(t, "", []spec.Step{step})
	h.events.add("nightly-a", "ENABLED", nightlyTags())
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if cron := serviceOf(t, m, "cron"); len(cron.Steps) != 0 {
		t.Errorf("steps = %+v, want none", cron.Steps)
	}
	if len(h.events.calls) != 0 {
		t.Errorf("a skipped events-rule step read EventBridge: %v", h.events.calls)
	}
}
