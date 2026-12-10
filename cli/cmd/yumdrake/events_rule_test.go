package main

import (
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/cli/internal/apispec"
)

func TestDescribeEventsRuleStepsNameEachRuleAndWhatHappensToIt(t *testing.T) {
	rules := []apispec.PinnedRule{
		{Name: "nightly-report", State: "ENABLED", Schedule: "cron(0 2 * * ? *)"},
		{Name: "on-upload", State: "ENABLED"},
		{Name: "paused-by-hand", State: "DISABLED", Schedule: "rate(1 day)"},
		{Name: "paused-by-us", State: "DISABLED", Schedule: "rate(1 day)", Resume: true},
	}
	disable := describeStep(apispec.StepPlan{Name: "stop-cron", Use: "events-rule", Do: "disable", Bus: "default", Rules: rules, ManagedRules: []string{"aws-managed"},
		UnsupportedRules: []apispec.UnsupportedRule{{Name: "trail", State: "ENABLED_WITH_ALL_CLOUDTRAIL_MANAGEMENT_EVENTS"}}})
	for _, fragment := range []string{
		"Disable 4 EventBridge rules on bus default",
		"nightly-report, enabled, cron(0 2 * * ? *): will be disabled and tagged yumdrake:resume",
		"on-upload, enabled, event pattern: will be disabled and tagged yumdrake:resume",
		"paused-by-hand, disabled, rate(1 day): left as it is",
		"paused-by-us, disabled, rate(1 day): left as it is (Yumdrake disabled it earlier)",
		"left alone because an AWS service manages them: aws-managed",
		"trail is in state ENABLED_WITH_ALL_CLOUDTRAIL_MANAGEMENT_EVENTS: left alone, its state cannot be put back by enabling it",
		"Not covered by Restore; a job with do: enable switches the rules back on.",
	} {
		if !strings.Contains(disable, fragment) {
			t.Errorf("disable text lacks %q:\n%s", fragment, disable)
		}
	}
	enable := describeStep(apispec.StepPlan{Name: "start-cron", Use: "events-rule", Do: "enable", Bus: "custom-bus", Rules: rules})
	for _, fragment := range []string{
		"Enable 4 EventBridge rules on bus custom-bus",
		"paused-by-us, disabled, rate(1 day): will be enabled and its tag removed",
		"paused-by-hand, disabled, rate(1 day): left as it is (not disabled by Yumdrake)",
		"nightly-report, enabled, cron(0 2 * * ? *): left as it is",
	} {
		if !strings.Contains(enable, fragment) {
			t.Errorf("enable text lacks %q:\n%s", fragment, enable)
		}
	}
}
