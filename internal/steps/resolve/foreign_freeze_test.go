package resolve_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// A freeze on an environment of an account the run changes (not its own
// environment) is a failed Frozen check, naming that environment.
func TestFreezeOfAChangedAccountsEnvironmentIsAFailedPreflightCheck(t *testing.T) {
	until := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	job := spec.Job{
		ID: testJobID, Labels: []string{"prod", "stage"},
		Groups: []spec.Group{{ID: "all", Services: []string{"web", "api"}}},
		Steps:  []spec.Step{{Name: "wipe", Use: "s3-action", Do: "delete", Group: "all", Target: "s3://other-bucket/old/", Account: "999988887777", MaxObjects: 5}},
	}
	rawJob, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	run := func(freeze store.Freeze) []string {
		h := newHarness()
		h.deps.AWS = func(_ context.Context, _, region, _ string) (aws.Config, error) {
			return aws.Config{Region: region}, nil
		}
		h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) {
			inv := inventory()
			inv.Environments = append(inv.Environments,
				spec.Environment{Name: "stage-1", Label: "stage", AWSAccount: "999988887777"},
				spec.Environment{Name: "stage-2", Label: "stage", AWSAccount: "999988887777"})
			return inv, nil
		}
		task := claimed(t, "prod", defaultSelection())
		task.Run.JobSnapshot = rawJob
		task.Leg.Input = store.FreezesInput([]store.Freeze{freeze})
		_, m := h.run(t, task)
		var details []string
		for _, c := range m.Checks {
			if c.Name == "Frozen" && c.Status == "failed" {
				details = append(details, c.Detail)
			}
		}
		return details
	}

	got := run(store.Freeze{Environment: "stage-2", Reason: "stage freeze", ExpiresAt: until})
	want := "stage freeze, until 2026-12-01 09:00 UTC (environment stage-2, account 999988887777)"
	if len(got) != 1 || got[0] != want {
		t.Errorf("Frozen checks = %q, want exactly %q", got, want)
	}
	if got := run(store.Freeze{Environment: "elsewhere-1", Reason: "x", ExpiresAt: until}); len(got) != 0 {
		t.Errorf("a freeze of an unrelated environment gave Frozen checks %q", got)
	}
}
