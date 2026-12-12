//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/changewindow"
)

func newChangeWindow(userID int64) changewindow.Window {
	return changewindow.Window{
		Name: "Prod hours", Environment: "prod", Weekdays: []time.Weekday{time.Tuesday, time.Wednesday, time.Thursday},
		Start: "09:00", End: "16:00", Timezone: "Europe/Berlin", Enabled: true, CreatedBy: userID,
	}
}

func TestChangeWindowCreateGetListUpdateDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	created, err := CreateChangeWindow(ctx, pool, newChangeWindow(fx.userID))
	if err != nil {
		t.Fatalf("CreateChangeWindow: %v", err)
	}
	if created.ID == 0 || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("created window lacks id or timestamps: %+v", created)
	}
	got, err := GetChangeWindow(ctx, pool, created.ID)
	if err != nil {
		t.Fatalf("GetChangeWindow: %v", err)
	}
	if got.Name != "Prod hours" || got.Environment != "prod" || got.Label != "" ||
		!reflect.DeepEqual(got.Weekdays, []time.Weekday{time.Tuesday, time.Wednesday, time.Thursday}) ||
		got.Start != "09:00" || got.End != "16:00" || got.Timezone != "Europe/Berlin" || !got.Enabled ||
		got.CreatedBy != fx.userID {
		t.Fatalf("GetChangeWindow = %+v", got)
	}

	label := changewindow.Window{
		Name: "A label window", Label: "production", Weekdays: []time.Weekday{time.Monday},
		Start: "08:00", End: "24:00", Timezone: "UTC", Enabled: true, CreatedBy: fx.userID,
	}
	second, err := CreateChangeWindow(ctx, pool, label)
	if err != nil {
		t.Fatalf("CreateChangeWindow label: %v", err)
	}
	windows, err := ListChangeWindows(ctx, pool)
	if err != nil || len(windows) != 2 {
		t.Fatalf("ListChangeWindows = %+v, %v; want 2 windows", windows, err)
	}
	if windows[0].ID != second.ID || windows[0].Name != "A label window" || windows[1].ID != created.ID {
		t.Errorf("ListChangeWindows order = %q, %q; want \"A label window\" first", windows[0].Name, windows[1].Name)
	}

	got.End = "17:00"
	got.Enabled = false
	updated, err := UpdateChangeWindow(ctx, pool, got)
	if err != nil {
		t.Fatalf("UpdateChangeWindow: %v", err)
	}
	if updated.End != "17:00" || updated.Enabled || updated.Name != "Prod hours" || updated.ID != created.ID ||
		updated.UpdatedAt.Before(updated.CreatedAt) {
		t.Errorf("UpdateChangeWindow = %+v", updated)
	}

	if err := DeleteChangeWindow(ctx, pool, created.ID); err != nil {
		t.Fatalf("DeleteChangeWindow: %v", err)
	}
	if _, err := GetChangeWindow(ctx, pool, created.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetChangeWindow after delete = %v, want ErrNotFound", err)
	}
	if err := DeleteChangeWindow(ctx, pool, created.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second DeleteChangeWindow = %v, want ErrNotFound", err)
	}
	missing := got
	missing.ID = 999999
	if _, err := UpdateChangeWindow(ctx, pool, missing); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateChangeWindow unknown id = %v, want ErrNotFound", err)
	}
}

func TestChangeWindowTableRefusesBrokenRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	cases := map[string]func(w *changewindow.Window){
		"environment and label both set": func(w *changewindow.Window) { w.Label = "production" },
		"neither environment nor label":  func(w *changewindow.Window) { w.Environment = "" },
		"no weekdays":                    func(w *changewindow.Window) { w.Weekdays = nil },
		"weekday 7":                      func(w *changewindow.Window) { w.Weekdays = []time.Weekday{7} },
		"start without leading zero":     func(w *changewindow.Window) { w.Start = "9:00" },
		"end 24:30":                      func(w *changewindow.Window) { w.End = "24:30" },
		"end before start":               func(w *changewindow.Window) { w.End = "08:00" },
		"empty timezone":                 func(w *changewindow.Window) { w.Timezone = "" },
		"empty name":                     func(w *changewindow.Window) { w.Name = "" },
	}
	for name, mutate := range cases {
		w := newChangeWindow(fx.userID)
		mutate(&w)
		if _, err := CreateChangeWindow(ctx, pool, w); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: CreateChangeWindow error = %v, want ErrInvalid", name, err)
		}
	}
}

func TestEmergencyStartRequestAndConfirm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	requester := fx.userID
	approver, err := CreateLocalUser(ctx, pool, fmt.Sprintf("approver-%d@example.com", time.Now().UnixNano()), "Approver", "local", "")
	if err != nil {
		t.Fatalf("CreateLocalUser approver: %v", err)
	}
	run := fx.insert(t, pool, "queued")
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	requested, err := RequestEmergencyStart(ctx, pool, EmergencyStart{RunID: run.ID, RequestedBy: requester, Reason: "hotfix", RequestedAt: at})
	if err != nil {
		t.Fatalf("RequestEmergencyStart: %v", err)
	}
	if requested.Confirmed() || requested.RunID != run.ID || requested.RequestedBy != requester || requested.Reason != "hotfix" {
		t.Fatalf("RequestEmergencyStart = %+v", requested)
	}

	stored, found, err := GetEmergencyStart(ctx, pool, run.ID)
	if err != nil || !found {
		t.Fatalf("GetEmergencyStart = %+v, %v, %v; want found", stored, found, err)
	}
	if stored.RunID != run.ID || stored.RequestedBy != requester || stored.Reason != "hotfix" || !stored.RequestedAt.Equal(at) || stored.Confirmed() {
		t.Errorf("GetEmergencyStart = %+v", stored)
	}

	if _, err := RequestEmergencyStart(ctx, pool, EmergencyStart{RunID: run.ID, RequestedBy: requester, Reason: "again", RequestedAt: at}); !errors.Is(err, ErrDuplicate) {
		t.Errorf("second RequestEmergencyStart = %v, want ErrDuplicate", err)
	}

	if _, err := ConfirmEmergencyStart(ctx, pool, run.ID, requester, at); !errors.Is(err, ErrInvalid) {
		t.Errorf("self-confirm = %v, want ErrInvalid", err)
	}

	confirmed, err := ConfirmEmergencyStart(ctx, pool, run.ID, approver.ID, at.Add(time.Minute))
	if err != nil {
		t.Fatalf("ConfirmEmergencyStart by second person: %v", err)
	}
	if !confirmed.Confirmed() || confirmed.ConfirmedBy == nil || *confirmed.ConfirmedBy != approver.ID {
		t.Errorf("ConfirmEmergencyStart = %+v, want confirmed by %d", confirmed, approver.ID)
	}
	if _, err := ConfirmEmergencyStart(ctx, pool, run.ID, approver.ID, at.Add(2*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Errorf("confirm twice = %v, want ErrNotFound", err)
	}

	other := fx.insert(t, pool, "queued")
	none, found, err := GetEmergencyStart(ctx, pool, other.ID)
	if err != nil || found {
		t.Errorf("GetEmergencyStart for a run with none = %+v, found %v, %v; want found false and nil error", none, found, err)
	}
	if _, err := RequestEmergencyStart(ctx, pool, EmergencyStart{RunID: other.ID, RequestedBy: requester, Reason: "", RequestedAt: at}); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty reason = %v, want ErrInvalid", err)
	}
}
