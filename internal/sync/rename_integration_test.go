//go:build integration

package sync

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestRenamingAJobInItsFileKeepsItsFreezeAndIsAudited(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	id := h.addJob(jobPath)
	h.pushJob(jobPath, "j1", fixture(t, "jobs/deploy-backend.yaml"))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	user, err := store.CreateLocalUser(ctx, h.pool, "freezer@example.test", "freezer", "local", "x")
	if err != nil {
		t.Fatal(err)
	}
	freeze, err := store.CreateFreeze(ctx, h.pool, store.Freeze{Environment: "dev-02", Jobs: []string{"deploy-backend", "other-job"},
		Reason: "hold", CreatedBy: user.ID, CreatedAt: h.clock, ExpiresAt: h.clock.Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}

	renamed := strings.Replace(string(fixture(t, "jobs/deploy-backend.yaml")), "job: deploy-backend", "job: deploy-backend-2", 1)
	h.pushJob(jobPath, "j2", []byte(renamed))
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	if got := h.job(id).JobID; got != "deploy-backend-2" {
		t.Fatalf("job id after the rename = %q, want deploy-backend-2", got)
	}

	// A new run of the renamed job is still held by the freeze.
	got, err := store.GetFreeze(ctx, h.pool, freeze.ID)
	if err != nil {
		t.Fatal(err)
	}
	run := store.Run{Environment: "dev-02", JobID: "deploy-backend-2"}
	if !got.Covers(run) || store.FrozenReason(run, []store.Freeze{got}) == "" {
		t.Fatalf("the freeze no longer covers the renamed job: jobs = %v", got.Jobs)
	}
	if !strings.Contains(strings.Join(got.Jobs, ","), "other-job") {
		t.Fatalf("the freeze lost its other jobs: %v", got.Jobs)
	}

	entries, err := store.ListAudit(ctx, h.pool, store.AuditFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range entries {
		if e.Action != "job.id_change" {
			continue
		}
		var detail map[string]any
		if err := json.Unmarshal(e.Detail, &detail); err != nil {
			t.Fatal(err)
		}
		found = e.Actor == "system" && detail["from"] == "deploy-backend" && detail["to"] == "deploy-backend-2"
	}
	if !found {
		t.Fatalf("no job.id_change audit entry from deploy-backend to deploy-backend-2 by the system: %+v", entries)
	}
}
