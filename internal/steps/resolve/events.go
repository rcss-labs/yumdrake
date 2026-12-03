package resolve

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	ebtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
)

// Check names of events-rule; each is followed by " <step name>".
const (
	checkRulesFound = "rules found"
	checkRuleLimit  = "rule limit"
)

// UnsupportedStateReason says why a rule in a state other than ENABLED and
// DISABLED is left alone.
const UnsupportedStateReason = "its state cannot be put back by enabling it"

// MaxRulesPerLeg is the most rules one leg of an events-rule step acts on.
const MaxRulesPerLeg = 50

// FoundRules is what FindRules saw on a bus: the rules to act on and the rules
// that match the tags but that an AWS service manages, which are left alone.
type FoundRules struct {
	Rules   []manifest.PinnedRule // sorted by name
	Managed []string              // sorted
	// Unsupported are matching rules in a state other than ENABLED and
	// DISABLED, sorted by name: enabling cannot put that state back.
	Unsupported []manifest.UnsupportedRule
}

// FindRules lists the rules of the selector's event bus that carry every tag
// of the selector, with their state, schedule and whether they carry the
// yumdrake:resume tag. Rules an AWS service manages (ManagedBy set) are
// reported apart and never returned as rules to act on. A rule deleted while
// the listing runs is skipped. A selector that matches more than a thousand
// rules gives ErrTooManyResources. Errors are *CallError, naming the action.
// The plan and the executor both use it, so what is pinned and what is checked
// are found the same way.
func FindRules(ctx context.Context, api EventsAPI, selector spec.TagSelector) (FoundRules, error) {
	var found FoundRules
	var token *string
	for {
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		page, err := api.ListRules(callCtx, &eventbridge.ListRulesInput{EventBusName: aws.String(selector.BusName()), NextToken: token})
		cancel()
		if err != nil {
			return FoundRules{}, &CallError{API: "events:ListRules", Err: err}
		}
		for _, rule := range page.Rules {
			tags, err := ruleTags(ctx, api, aws.ToString(rule.Arn))
			if err != nil {
				var api smithy.APIError
				if errors.As(err, &api) && api.ErrorCode() == "ResourceNotFoundException" {
					continue
				}
				return FoundRules{}, &CallError{API: "events:ListTagsForResource", Err: err}
			}
			if !ruleHasTags(tags, selector.Tags) {
				continue
			}
			name := aws.ToString(rule.Name)
			if aws.ToString(rule.ManagedBy) != "" {
				found.Managed = append(found.Managed, name)
				continue
			}
			if state := string(rule.State); state != string(ebtypes.RuleStateEnabled) && state != string(ebtypes.RuleStateDisabled) {
				found.Unsupported = append(found.Unsupported, manifest.UnsupportedRule{Name: name, State: state})
				continue
			}
			_, resume := tags[resumestate.ResumeTagKey]
			found.Rules = append(found.Rules, manifest.PinnedRule{
				Name: name, ARN: aws.ToString(rule.Arn), State: string(rule.State),
				Schedule: aws.ToString(rule.ScheduleExpression), Resume: resume,
			})
		}
		if len(found.Rules) > maxFoundResources {
			return FoundRules{}, ErrTooManyResources
		}
		if page.NextToken == nil || aws.ToString(page.NextToken) == "" {
			break
		}
		token = page.NextToken
	}
	sort.Slice(found.Rules, func(i, j int) bool { return found.Rules[i].Name < found.Rules[j].Name })
	sort.Strings(found.Managed)
	sort.Slice(found.Unsupported, func(i, j int) bool { return found.Unsupported[i].Name < found.Unsupported[j].Name })
	return found, nil
}

// ruleTags reads the tags of one rule.
func ruleTags(ctx context.Context, api EventsAPI, arn string) (map[string]string, error) {
	callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	out, err := api.ListTagsForResource(callCtx, &eventbridge.ListTagsForResourceInput{ResourceARN: aws.String(arn)})
	if err != nil {
		return nil, err
	}
	tags := make(map[string]string, len(out.Tags))
	for _, tag := range out.Tags {
		tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	return tags, nil
}

// ruleHasTags says whether the rule's tags hold every wanted key and value.
func ruleHasTags(have, want map[string]string) bool {
	for key, value := range want {
		if got, ok := have[key]; !ok || got != value {
			return false
		}
	}
	return true
}

// RuleStateEnabled is the state of a rule that fires.
const RuleStateEnabled = string(ebtypes.RuleStateEnabled)

// planRules finds the rules of an events-rule step and pins them in the step's
// plan, with the checks that fail before anything changes.
func (s *serviceRun) planRules(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	found := checkRulesFound + " " + step.Name
	selector := s.t.env.Events
	fail := func(name, detail string) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
	}
	clients, err := s.r.clientsForAccount(ctx, s.r.run.AWSAccount, selector.Region)
	if err != nil {
		fail(found, ErrorDetail("sign-in", err))
		return
	}
	if clients.Events == nil {
		fail(found, "this runner has no EventBridge client")
		return
	}
	var rules FoundRules
	err = s.call(ctx, "events:ListRules", FormatTags(selector.Tags), func(ctx context.Context) (callErr error) {
		rules, callErr = FindRules(ctx, clients.Events, *selector)
		return callErr
	})
	limit := checkRuleLimit + " " + step.Name
	switch {
	case errors.Is(err, ErrTooManyResources):
		fail(limit, fmt.Sprintf("more than %d rules match, at most %d are allowed", maxFoundResources, MaxRulesPerLeg))
		return
	case err != nil:
		fail(found, ErrorDetail(APIOf(err, "events:ListRules"), err))
		return
	case len(rules.Rules) == 0 && len(rules.Managed)+len(rules.Unsupported) > 0:
		var left []string
		for _, name := range rules.Managed {
			left = append(left, name+" (managed by an AWS service)")
		}
		for _, rule := range rules.Unsupported {
			left = append(left, fmt.Sprintf("%s (state %s: %s)", rule.Name, rule.State, UnsupportedStateReason))
		}
		fail(found, fmt.Sprintf("%s on bus %s in %s matched the tags %s but every one was left alone: %s",
			noun(len(left), "rule", "rules"), selector.BusName(), selector.Region, FormatTags(selector.Tags), strings.Join(left, "; ")))
		return
	case len(rules.Rules) == 0:
		fail(found, fmt.Sprintf("no rule on bus %s in %s has the tags %s", selector.BusName(), selector.Region, FormatTags(selector.Tags)))
		return
	}
	detail := fmt.Sprintf("%d rules on bus %s in %s have the tags %s", len(rules.Rules), selector.BusName(), selector.Region, FormatTags(selector.Tags))
	if len(rules.Managed) > 0 {
		detail += "; left alone because an AWS service manages them: " + strings.Join(rules.Managed, ", ")
	}
	if len(rules.Unsupported) > 0 {
		names := make([]string, len(rules.Unsupported))
		for i, rule := range rules.Unsupported {
			names[i] = rule.Name
		}
		detail += "; left alone because " + UnsupportedStateReason + ": " + strings.Join(names, ", ")
	}
	s.add(&s.core, found, "passed", detail)
	if len(rules.Rules) > MaxRulesPerLeg {
		fail(limit, fmt.Sprintf("%d rules match, at most %d are allowed", len(rules.Rules), MaxRulesPerLeg))
		return
	}
	s.add(&s.core, limit, "passed", fmt.Sprintf("%d of at most %d", len(rules.Rules), MaxRulesPerLeg))
	plan.Rules, plan.ManagedRules, plan.UnsupportedRules = rules.Rules, rules.Managed, rules.Unsupported
}

// noun writes a count with its noun: "1 rule", "2 rules".
func noun(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}
