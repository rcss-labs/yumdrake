package engine

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestNotifyChannel(t *testing.T) {
	approval := func(slack string) *spec.Approval { return &spec.Approval{Labels: []string{"prod"}, Slack: slack} }
	tests := []struct {
		name         string
		job          spec.Job
		wantApproval string
		wantProgress string
	}{
		{"approval channel set", spec.Job{SlackChannel: "#deploys", Approval: approval("#approvers")}, "#approvers", "#deploys"},
		{"approval none", spec.Job{SlackChannel: "#deploys", Approval: approval(spec.ApprovalSlackNone)}, "", "#deploys"},
		{"approval channel absent follows notify", spec.Job{SlackChannel: "#deploys", Approval: approval("")}, "#deploys", "#deploys"},
		{"no approval block", spec.Job{SlackChannel: "#deploys"}, "#deploys", "#deploys"},
		{"approval channel without notify", spec.Job{Approval: approval("#approvers")}, "#approvers", ""},
		{"nothing set", spec.Job{Approval: approval("")}, "", ""},
		{"same channel for both", spec.Job{SlackChannel: "#same", Approval: approval("#same")}, "#same", "#same"},
	}
	approvalKinds := []string{notify.KindApprovalRequested, notify.KindApproved, notify.KindRejected, notify.KindApprovalExpired}
	progressKinds := []string{notify.KindStarted, notify.KindFinished}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, kind := range approvalKinds {
				if got := notifyChannel(tt.job, kind); got != tt.wantApproval {
					t.Errorf("notifyChannel(%s) = %q, want %q", kind, got, tt.wantApproval)
				}
			}
			for _, kind := range progressKinds {
				if got := notifyChannel(tt.job, kind); got != tt.wantProgress {
					t.Errorf("notifyChannel(%s) = %q, want %q", kind, got, tt.wantProgress)
				}
			}
		})
	}
}

func TestNotifyOnFiltersSlackButNotAnApprovalChannelOfItsOwn(t *testing.T) {
	approval := func(slack string) *spec.Approval { return &spec.Approval{Labels: []string{"prod"}, Slack: slack} }
	tests := []struct {
		name  string
		job   spec.Job
		kind  string
		event string
		want  string
	}{
		{"listed event is sent", spec.Job{SlackChannel: "#d", NotifyOn: []string{"failed"}}, notify.KindFinished, "failed", "#d"},
		{"unlisted event is not", spec.Job{SlackChannel: "#d", NotifyOn: []string{"failed"}}, notify.KindFinished, "succeeded", ""},
		{"started is filtered too", spec.Job{SlackChannel: "#d", NotifyOn: []string{"failed"}}, notify.KindStarted, "started", ""},
		{"no on sends everything", spec.Job{SlackChannel: "#d"}, notify.KindFinished, "succeeded", "#d"},
		{"approval channel of its own is not filtered", spec.Job{SlackChannel: "#d", NotifyOn: []string{"failed"}, Approval: approval("#approvers")}, notify.KindApproved, "approved", "#approvers"},
		{"approval following notify.slack is filtered", spec.Job{SlackChannel: "#d", NotifyOn: []string{"failed"}, Approval: approval("")}, notify.KindApproved, "approved", ""},
		{"approval following notify.slack and listed", spec.Job{SlackChannel: "#d", NotifyOn: []string{"approved"}, Approval: approval("")}, notify.KindApproved, "approved", "#d"},
		{"approval none stays none", spec.Job{SlackChannel: "#d", Approval: approval(spec.ApprovalSlackNone)}, notify.KindApproved, "approved", ""},
		{"a webhook-only job has no Slack channel", spec.Job{Webhook: &spec.Webhook{URL: "https://h.example.com/y"}}, notify.KindFinished, "failed", ""},
		{"a refused schedule is filtered", spec.Job{SlackChannel: "#d", NotifyOn: []string{"failed"}}, notify.KindScheduleRefused, "schedule_refused", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := slackChannelFor(tt.job, tt.kind, tt.event); got != tt.want {
				t.Errorf("slackChannelFor = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWebhookWantedFollowsOnAndSkipsEventsWithoutARun(t *testing.T) {
	hook := &spec.Webhook{URL: "https://h.example.com/y"}
	tests := []struct {
		name  string
		job   spec.Job
		kind  string
		event string
		want  bool
	}{
		{"no webhook", spec.Job{SlackChannel: "#d"}, notify.KindFinished, "failed", false},
		{"every event without on", spec.Job{Webhook: hook}, notify.KindStarted, "started", true},
		{"listed", spec.Job{Webhook: hook, NotifyOn: []string{"failed"}}, notify.KindFinished, "failed", true},
		{"not listed", spec.Job{Webhook: hook, NotifyOn: []string{"failed"}}, notify.KindFinished, "succeeded", false},
		{"approval events are filtered by on, and approval.slack does not matter", spec.Job{Webhook: hook, NotifyOn: []string{"failed"}, Approval: &spec.Approval{Slack: "#a"}}, notify.KindApproved, "approved", false},
		{"approval events are sent without on, even when approval.slack is none", spec.Job{Webhook: hook, Approval: &spec.Approval{Slack: spec.ApprovalSlackNone}}, notify.KindApproved, "approved", true},
		{"a refused schedule has no run to send", spec.Job{Webhook: hook}, notify.KindScheduleRefused, "schedule_refused", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := webhookWanted(tt.job, tt.kind, tt.event); got != tt.want {
				t.Errorf("webhookWanted = %v, want %v", got, tt.want)
			}
		})
	}
}
