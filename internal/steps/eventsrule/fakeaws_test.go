package eventsrule

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	ebtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const (
	account = "111111111111"
	region  = "eu-central-1"
	runID   = 1042
	legID   = 5001
)

// refusal is an HTTP answer with a status: 4xx is a definite refusal.
func refusal(status int, code string) error {
	return &awshttp.ResponseError{RequestID: "req-" + code, ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
		Err:      &smithy.GenericAPIError{Code: code, Message: "secret detail"},
	}}
}

var errDropped = errors.New("connection reset by peer")

// fakeRule is one rule of the fake.
type fakeRule struct {
	bus, name, state, schedule, managedBy string
	tags                                  map[string]string
}

// fakeEvents is an in-memory EventBridge behind EventsAPI. Every call is
// logged as "<action> bus=<bus> <rule>" with the bus the call named.
type fakeEvents struct {
	mu    sync.Mutex
	rules []*fakeRule
	calls []string
	// failNext are errors by "<action> <rule>"; applyThenErr applies the change
	// and then returns the error, as a dropped reply does.
	failNext     map[string][]error
	applyThenErr map[string]error
	// afterList runs once after a listing has been answered, to change the
	// world between the listing and what follows.
	afterList func()
}

func newFakeEvents() *fakeEvents {
	return &fakeEvents{failNext: map[string][]error{}, applyThenErr: map[string]error{}}
}

func (f *fakeEvents) add(bus, name, state string, tags map[string]string) *fakeRule {
	rule := &fakeRule{bus: bus, name: name, state: state, tags: tags, schedule: "cron(0 2 * * ? *)"}
	if rule.tags == nil {
		rule.tags = map[string]string{}
	}
	f.rules = append(f.rules, rule)
	return rule
}

func busOf(name *string) string {
	if aws.ToString(name) == "" {
		return "default"
	}
	return aws.ToString(name)
}

func (f *fakeEvents) arn(rule *fakeRule) string {
	if busOf(&rule.bus) == "default" {
		return "arn:aws:events:" + region + ":" + account + ":rule/" + rule.name
	}
	return "arn:aws:events:" + region + ":" + account + ":rule/" + rule.bus + "/" + rule.name
}

func (f *fakeEvents) byARN(arn string) *fakeRule {
	for _, rule := range f.rules {
		if f.arn(rule) == arn {
			return rule
		}
	}
	return nil
}

func (f *fakeEvents) byName(bus, name string) *fakeRule {
	for _, rule := range f.rules {
		if busOf(&rule.bus) == bus && rule.name == name {
			return rule
		}
	}
	return nil
}

// begin logs the call and returns the injected error, if any. Callers hold mu.
func (f *fakeEvents) begin(action, bus, rule string) error {
	f.calls = append(f.calls, strings.TrimSpace(action+" bus="+bus+" "+rule))
	key := action + " " + rule
	if queue := f.failNext[key]; len(queue) > 0 {
		f.failNext[key] = queue[1:]
		return queue[0]
	}
	return nil
}

// count says how many calls start with prefix.
func (f *fakeEvents) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, call := range f.calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

func (f *fakeEvents) changeCalls() int {
	return f.count("events:DisableRule") + f.count("events:EnableRule") + f.count("events:TagResource") + f.count("events:UntagResource")
}

func (f *fakeEvents) ListRules(_ context.Context, in *eventbridge.ListRulesInput, _ ...func(*eventbridge.Options)) (*eventbridge.ListRulesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bus := busOf(in.EventBusName)
	if err := f.begin("events:ListRules", bus, ""); err != nil {
		return nil, err
	}
	out := &eventbridge.ListRulesOutput{}
	if f.afterList != nil {
		defer func() { f.afterList(); f.afterList = nil }()
	}
	for _, rule := range f.rules {
		if busOf(&rule.bus) != bus {
			continue
		}
		item := ebtypes.Rule{Name: aws.String(rule.name), Arn: aws.String(f.arn(rule)), State: ebtypes.RuleState(rule.state), ScheduleExpression: aws.String(rule.schedule)}
		if rule.managedBy != "" {
			item.ManagedBy = aws.String(rule.managedBy)
		}
		out.Rules = append(out.Rules, item)
	}
	return out, nil
}

func (f *fakeEvents) ListTagsForResource(_ context.Context, in *eventbridge.ListTagsForResourceInput, _ ...func(*eventbridge.Options)) (*eventbridge.ListTagsForResourceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rule := f.byARN(aws.ToString(in.ResourceARN))
	if err := f.begin("events:ListTagsForResource", "", aws.ToString(in.ResourceARN)); err != nil {
		return nil, err
	}
	out := &eventbridge.ListTagsForResourceOutput{}
	if rule == nil {
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "gone"}
	}
	for k, v := range rule.tags {
		out.Tags = append(out.Tags, ebtypes.Tag{Key: aws.String(k), Value: aws.String(v)})
	}
	return out, nil
}

func (f *fakeEvents) DescribeRule(_ context.Context, in *eventbridge.DescribeRuleInput, _ ...func(*eventbridge.Options)) (*eventbridge.DescribeRuleOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	bus := busOf(in.EventBusName)
	if err := f.begin("events:DescribeRule", bus, aws.ToString(in.Name)); err != nil {
		return nil, err
	}
	rule := f.byName(bus, aws.ToString(in.Name))
	if rule == nil {
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "gone"}
	}
	return &eventbridge.DescribeRuleOutput{Name: aws.String(rule.name), Arn: aws.String(f.arn(rule)), State: ebtypes.RuleState(rule.state)}, nil
}

// apply is the shared body of the four change calls.
func (f *fakeEvents) apply(action, bus, name string, change func(rule *fakeRule)) error {
	rule := f.byName(bus, name)
	err := f.begin(action, bus, name)
	if err != nil {
		return err
	}
	if rule == nil {
		return &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "gone"}
	}
	change(rule)
	return f.applyThenErr[action+" "+name]
}

func (f *fakeEvents) DisableRule(_ context.Context, in *eventbridge.DisableRuleInput, _ ...func(*eventbridge.Options)) (*eventbridge.DisableRuleOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	err := f.apply("events:DisableRule", busOf(in.EventBusName), aws.ToString(in.Name), func(r *fakeRule) { r.state = "DISABLED" })
	return &eventbridge.DisableRuleOutput{}, err
}

func (f *fakeEvents) EnableRule(_ context.Context, in *eventbridge.EnableRuleInput, _ ...func(*eventbridge.Options)) (*eventbridge.EnableRuleOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	err := f.apply("events:EnableRule", busOf(in.EventBusName), aws.ToString(in.Name), func(r *fakeRule) { r.state = "ENABLED" })
	return &eventbridge.EnableRuleOutput{}, err
}

func (f *fakeEvents) TagResource(_ context.Context, in *eventbridge.TagResourceInput, _ ...func(*eventbridge.Options)) (*eventbridge.TagResourceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rule := f.byARN(aws.ToString(in.ResourceARN))
	if rule == nil {
		f.calls = append(f.calls, "events:TagResource unknown-arn")
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "gone"}
	}
	err := f.apply("events:TagResource", busOf(&rule.bus), rule.name, func(r *fakeRule) {
		for _, tag := range in.Tags {
			r.tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
		}
	})
	return &eventbridge.TagResourceOutput{}, err
}

func (f *fakeEvents) UntagResource(_ context.Context, in *eventbridge.UntagResourceInput, _ ...func(*eventbridge.Options)) (*eventbridge.UntagResourceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rule := f.byARN(aws.ToString(in.ResourceARN))
	if rule == nil {
		f.calls = append(f.calls, "events:UntagResource unknown-arn")
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "gone"}
	}
	err := f.apply("events:UntagResource", busOf(&rule.bus), rule.name, func(r *fakeRule) {
		for _, key := range in.TagKeys {
			delete(r.tags, key)
		}
	})
	return &eventbridge.UntagResourceOutput{}, err
}
