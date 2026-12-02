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
