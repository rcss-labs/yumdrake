package notify

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

const stepApprovalURL = "https://yum.example.com"

func stepApprovalNotice(event string) StepApprovalNotice {
	expires := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	return StepApprovalNotice{
		Approval: store.StepApproval{
			ID: 7, RunID: 42, Title: "Ship it", Summary: "",
			ApproverGroups: []string{"release"}, ApproverUsers: []string{"x@y"},
			Required: 1, ExpiresAt: expires,
		},
		Event: event, Job: "deploy-api", Environment: "prod-eu",
		RequestedBy: "alice", Channel: "#approvals", PublicURL: stepApprovalURL,
	}
}

func TestStepApprovalTextRequested(t *testing.T) {
	const runLink = "\nhttps://yum.example.com/runs/42"
	header := "Approval needed in run #42 (deploy-api in prod-eu, started by alice): Ship it"
	expires := "Expires 2026-12-19 10:00:00 UTC"

	t.Run("approvers, expiry and run link", func(t *testing.T) {
		n := stepApprovalNotice(StepApprovalRequested)
		got, err := stepApprovalText(n, n.PublicURL)
		if err != nil {
			t.Fatalf("stepApprovalText: %v", err)
		}
		want := header + "\nApprovers: groups release; people x@y\n" + expires + runLink
		if got != want {
			t.Errorf("got\n%q\nwant\n%q", got, want)
		}
	})

	t.Run("needs N approvals when more than one is required", func(t *testing.T) {
		n := stepApprovalNotice(StepApprovalRequested)
		n.Approval.Required = 2
		got, err := stepApprovalText(n, n.PublicURL)
		if err != nil {
			t.Fatalf("stepApprovalText: %v", err)
		}
		if !strings.Contains(got, "\nNeeds 2 approvals\n") {
			t.Errorf("want a Needs 2 approvals line, got\n%s", got)
		}
	})

	t.Run("an empty approvers part is omitted", func(t *testing.T) {
		n := stepApprovalNotice(StepApprovalRequested)
		n.Approval.ApproverUsers = nil
		got, err := stepApprovalText(n, n.PublicURL)
		if err != nil {
			t.Fatalf("stepApprovalText: %v", err)
		}
		if !strings.Contains(got, "\nApprovers: groups release\n") {
			t.Errorf("want only the groups in the approvers line, got\n%s", got)
		}
	})

	t.Run("summary is cut to ten lines", func(t *testing.T) {
		n := stepApprovalNotice(StepApprovalRequested)
		var lines []string
		for i := 1; i <= 12; i++ {
			lines = append(lines, "line "+string(rune('a'+i-1)))
		}
		n.Approval.Summary = strings.Join(lines, "\n")
		got, err := stepApprovalText(n, n.PublicURL)
		if err != nil {
			t.Fatalf("stepApprovalText: %v", err)
		}
		want := strings.Join(lines[:10], "\n") + "\n…" + runLink
		if !strings.HasSuffix(got, "\n"+expires+"\n"+want) {
			t.Errorf("summary not cut to ten lines with an ellipsis, got\n%q", got)
		}
		if strings.Contains(got, "line k") {
			t.Errorf("line 11 must not be listed, got\n%q", got)
		}
	})

	t.Run("link line appears when set", func(t *testing.T) {
		n := stepApprovalNotice(StepApprovalRequested)
		n.Approval.Link = "https://ci.example.com/x?a=1&b=2"
		got, err := stepApprovalText(n, n.PublicURL)
		if err != nil {
			t.Fatalf("stepApprovalText: %v", err)
		}
		want := "\nLink: https://ci.example.com/x?a=1&amp;b=2" + runLink
		if !strings.HasSuffix(got, want) {
			t.Errorf("want the escaped link line before the run link, got\n%q", got)
		}
	})

	t.Run("values are escaped for Slack", func(t *testing.T) {
		n := stepApprovalNotice(StepApprovalRequested)
		n.Approval.Title = "<b>&"
		got, err := stepApprovalText(n, n.PublicURL)
		if err != nil {
			t.Fatalf("stepApprovalText: %v", err)
		}
		if !strings.Contains(got, "): &lt;b&gt;&amp;\n") {
			t.Errorf("title not escaped, got\n%q", got)
		}
		if strings.Contains(got, "<b>") {
			t.Errorf("raw markup in message:\n%s", got)
		}
	})
}

func TestStepApprovalTextDecided(t *testing.T) {
	const runLink = "\nhttps://yum.example.com/runs/42"
	const where = "(deploy-api in prod-eu)"

	approved := stepApprovalNotice(StepApprovalApproved)
	approved.By = "bob"
	rejected := stepApprovalNotice(StepApprovalRejected)
	rejected.By = "bob"
	rejected.Approval.Comment = "wrong <env>"
	expired := stepApprovalNotice(StepApprovalExpired)

	tests := []struct {
		name string
		n    StepApprovalNotice
		want string
	}{
		{"approved", approved, "Approved by bob in run #42 " + where + ": Ship it" + runLink},
		{"rejected with comment", rejected,
			"Rejected by bob in run #42 " + where + ": Ship it\nComment: wrong &lt;env&gt;" + runLink},
		{"expired", expired, "Nobody approved in time in run #42 " + where + ": Ship it" + runLink},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stepApprovalText(tc.n, tc.n.PublicURL)
			if err != nil {
				t.Fatalf("stepApprovalText: %v", err)
			}
			if got != tc.want {
				t.Errorf("got\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

func TestStepApprovalNoChannelQueuesNothing(t *testing.T) {
	for _, channel := range []string{"", "none"} {
		n := stepApprovalNotice(StepApprovalRequested)
		n.Channel = channel
		// A nil transaction would panic if the function touched the database.
		if err := EnqueueStepApproval(context.Background(), nil, n, time.Now()); err != nil {
			t.Errorf("channel %q: EnqueueStepApproval = %v, want nil", channel, err)
		}
	}
}

func TestStepApprovalUnknownEvent(t *testing.T) {
	n := stepApprovalNotice("bogus")
	if _, err := stepApprovalText(n, n.PublicURL); err == nil {
		t.Errorf("unknown event: want an error")
	}
}
