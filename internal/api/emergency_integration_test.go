//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/changewindow"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestEmergencyStartEndpoints(t *testing.T) {
	f := newRunFixture(t)
	days := []time.Weekday{time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday}
	if _, err := store.CreateChangeWindow(context.Background(), f.pool, changewindow.Window{
		Name: "dev hours", Environment: devEnvironment, Weekdays: days, Start: "00:00", End: "00:01",
		Timezone: "UTC", Enabled: true, CreatedBy: f.admin.ID,
	}); err != nil {
		t.Fatalf("CreateChangeWindow: %v", err)
	}
	runner := f.userWith("runner", store.Grant{Action: "run"})
	approver := f.userWith("approver", store.Grant{Action: "approve"})

	runID := f.newRun(f.jobID, devEnvironment, "s1")
	f.exec(`UPDATE runs SET state = 'queued' WHERE id = $1`, runID)
	base := fmt.Sprintf("/api/v1/runs/%d/emergency-start", runID)

	if code, body := f.doRaw("POST", base, runner, map[string]any{"reason": ""}); code != http.StatusBadRequest {
		t.Errorf("empty reason = %d %s, want 400", code, body)
	}
	if code, body := f.doRaw("POST", base, runner, map[string]any{"reason": "customer outage"}); code != http.StatusOK {
		t.Fatalf("request = %d %s, want 200", code, body)
	}
	if code, body := f.doRaw("POST", base, runner, map[string]any{"reason": "again"}); code != http.StatusConflict {
		t.Errorf("second request = %d %s, want 409", code, body)
	}
	if code, body := f.doRaw("POST", base+"/confirm", runner, nil); code != http.StatusForbidden {
		t.Errorf("confirm by someone without approve = %d %s, want 403", code, body)
	}
	if code, body := f.doRaw("POST", base+"/confirm", approver, nil); code != http.StatusOK {
		t.Errorf("confirm by another approver = %d %s, want 200", code, body)
	}
	if code, body := f.doRaw("POST", "/api/v1/runs/999999/emergency-start", runner, map[string]any{"reason": "x"}); code != http.StatusNotFound {
		t.Errorf("unknown run = %d %s, want 404", code, body)
	}
}

func TestEmergencyStartConfirmBySamePersonIsForbidden(t *testing.T) {
	f := newRunFixture(t)
	days := []time.Weekday{time.Sunday, time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday}
	if _, err := store.CreateChangeWindow(context.Background(), f.pool, changewindow.Window{
		Name: "dev hours", Environment: devEnvironment, Weekdays: days, Start: "00:00", End: "00:01",
		Timezone: "UTC", Enabled: true, CreatedBy: f.admin.ID,
	}); err != nil {
		t.Fatalf("CreateChangeWindow: %v", err)
	}
	both := f.userWith("both", store.Grant{Action: "run"}, store.Grant{Action: "approve"})
	runID := f.newRun(f.jobID, devEnvironment, "s1")
	f.exec(`UPDATE runs SET state = 'queued' WHERE id = $1`, runID)
	base := fmt.Sprintf("/api/v1/runs/%d/emergency-start", runID)
	if code, body := f.doRaw("POST", base, both, map[string]any{"reason": "outage"}); code != http.StatusOK {
		t.Fatalf("request = %d %s, want 200", code, body)
	}
	if code, body := f.doRaw("POST", base+"/confirm", both, nil); code != http.StatusForbidden {
		t.Errorf("confirm by the same person = %d %s, want 403", code, body)
	}
}
