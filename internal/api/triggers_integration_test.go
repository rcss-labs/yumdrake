//go:build integration

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func triggerPath(f *webhookFixture, name, suffix string) string {
	return fmt.Sprintf("/api/v1/jobs/%d/triggers/%s%s", f.jobID, name, suffix)
}

// unswitched removes the switched-on rows, so the triggers are only in the job's file.
func (f *webhookFixture) unswitched() {
	f.t.Helper()
	f.exec("DELETE FROM triggers")
}

func TestTriggersOfAJobAreListedWithTheirState(t *testing.T) {
	f := newWebhookFixture(t)
	plain := f.userWith("plain")
	rec := f.as(plain, "GET", fmt.Sprintf("/api/v1/jobs/%d/triggers", f.jobID), nil)
	f.expect(rec, http.StatusOK, "")
	body := decodeObject(t, rec)
	rows, _ := body["triggers"].([]any)
	if len(rows) != 2 {
		t.Fatalf("triggers = %v", body)
	}
	hook := rows[0].(map[string]any)
	if hook["name"] != "from-pipeline" || hook["on"] != "webhook" || hook["state"] != "active" || hook["can_enable"] != false || hook["can_manage"] != false ||
		hook["owner_name"] != "owner" || !strings.HasSuffix(fmt.Sprint(hook["fire_url"]), fmt.Sprintf("/api/v1/triggers/%d/fire", f.hookID)) {
		t.Errorf("webhook = %v", hook)
	}
	if found := nullSlices(reflect.TypeFor[triggerListResponse](), rec.Body.Bytes(), ""); len(found) > 0 {
		t.Errorf("null lists: %v", found)
	}
	f.unswitched()
	rec = f.as(plain, "GET", fmt.Sprintf("/api/v1/jobs/%d/triggers", f.jobID), nil)
	rows, _ = decodeObject(t, rec)["triggers"].([]any)
	if first := rows[0].(map[string]any); first["state"] != "off" || first["id"] != nil || first["fire_url"] != "" {
		t.Errorf("a trigger nobody switched on is off and has no number: %v", first)
	}
}

func TestSwitchingOnNeedsThePermissionToRunAndMakesTheCallerTheOwner(t *testing.T) {
	f := newWebhookFixture(t)
	f.unswitched()
	stranger := f.userWith("stranger")
	if rec := f.as(stranger, "POST", triggerPath(f, "from-pipeline", "/enable"), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("without run permission = %d", rec.Code)
	}
	runner, runnerID := f.userWithID("runner", store.Grant{Action: "run"})
	rec := f.as(runner, "POST", triggerPath(f, "from-pipeline", "/enable"), nil)
	f.expect(rec, http.StatusOK, "")
	body := decodeObject(t, rec)
	if body["state"] != "active" || int64(body["owner_id"].(float64)) != runnerID || body["owner_name"] != "runner" {
		t.Errorf("trigger = %v", body)
	}
	if got := f.auditActions(); !slices.Contains(got, "trigger.enable") {
		t.Errorf("audit = %v, want trigger.enable", got)
	}
	// Someone else switching it on takes it over.
	other, otherID := f.userWithID("other", store.Grant{Action: "run"})
	rec = f.as(other, "POST", triggerPath(f, "from-pipeline", "/enable"), nil)
	if got := decodeObject(t, rec); int64(got["owner_id"].(float64)) != otherID {
		t.Errorf("owner after a second switch on = %v", got["owner_id"])
	}
	// The run permission is checked for the trigger's environment, not anywhere.
	prodOnly, _ := f.userWithID("prodonly", store.Grant{Action: "run", Label: "prod"})
	if rec := f.as(prodOnly, "POST", triggerPath(f, "new-backend", "/enable"), nil); rec.Code != http.StatusForbidden {
		t.Errorf("a prod-only runner switching on a dev trigger = %d", rec.Code)
	}
}

// The first look happens inside the switch-on, so a version published after
// the call returned is new even when it appears before the first sweep.
func TestAVersionPublishedRightAfterSwitchingOnStartsARun(t *testing.T) {
	f := newWebhookFixture(t)
	f.unswitched()
	runner := f.userWith("runner", store.Grant{Action: "run"})
	f.expect(f.as(runner, "POST", triggerPath(f, "new-backend", "/enable"), nil), http.StatusOK, "")
	f.lister.set(nil, "1.0.2", "1.0.1") // published after the call returned, before any sweep
	if err := f.engine.PollTriggers(context.Background()); err != nil {
		t.Fatalf("PollTriggers: %v", err)
	}
	if got := f.runs(); got != 1 {
		t.Errorf("runs = %d, want 1 for the version published after switching on", got)
	}
}

// Switching on again replaces an existing row (the ON CONFLICT path), which must take the first look too.
func TestAVersionPublishedRightAfterSwitchingOnAgainStartsARun(t *testing.T) {
	for name, switchOff := range map[string]func(f *webhookFixture, owner string){
		"switched off by its owner": func(f *webhookFixture, owner string) {
			f.expect(f.as(owner, "POST", triggerPath(f, "new-backend", "/disable"), nil), http.StatusOK, "")
		},
		"switched off by a change of the file": func(f *webhookFixture, _ string) {
			f.exec("UPDATE triggers SET state = 'off', off_reason = 'the trigger''s definition changed' WHERE id = $1", f.newVersionID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWebhookFixture(t)
			runner, _ := f.userWithID("runner", store.Grant{Action: "run"})
			f.expect(f.as(runner, "POST", triggerPath(f, "new-backend", "/enable"), nil), http.StatusOK, "")
			switchOff(f, runner)
			f.expect(f.as(runner, "POST", triggerPath(f, "new-backend", "/enable"), nil), http.StatusOK, "")
			f.lister.set(nil, "1.0.2", "1.0.1")
			if err := f.engine.PollTriggers(context.Background()); err != nil {
				t.Fatalf("PollTriggers: %v", err)
			}
			if got := f.runs(); got != 1 {
				t.Errorf("runs = %d, want 1 for the version published after switching on again", got)
			}
		})
	}
}

// Resuming takes the first look inside the call: what was published during the pause starts nothing, what is
// published after the call returned does.
func TestResumingTakesTheFirstLookInsideTheCall(t *testing.T) {
	f := newWebhookFixture(t)
	f.unswitched()
	runner := f.userWith("runner", store.Grant{Action: "run"})
	f.expect(f.as(runner, "POST", triggerPath(f, "new-backend", "/enable"), nil), http.StatusOK, "")
	f.expect(f.as(runner, "POST", triggerPath(f, "new-backend", "/pause"), nil), http.StatusOK, "")
	f.lister.set(nil, "1.0.2", "1.0.1") // published during the pause
	f.expect(f.as(runner, "POST", triggerPath(f, "new-backend", "/resume"), nil), http.StatusOK, "")
	f.lister.set(nil, "1.0.3", "1.0.2", "1.0.1") // published after the call returned, before any sweep
	if err := f.engine.PollTriggers(context.Background()); err != nil {
		t.Fatalf("PollTriggers: %v", err)
	}
	if got := f.runs(); got != 1 {
		t.Fatalf("runs = %d, want 1 (1.0.3 only)", got)
	}
	var selection string
	if err := f.pool.QueryRow(context.Background(), "SELECT selection::text FROM runs").Scan(&selection); err != nil || !strings.Contains(selection, "1.0.3") {
		t.Errorf("the run's selection = %s (%v), want version 1.0.3: the one published during the pause starts nothing", selection, err)
	}
}

func TestResumingIsRefusedWhenTheVersionsCannotBeListed(t *testing.T) {
	f := newWebhookFixture(t)
	f.unswitched()
	runner := f.userWith("runner", store.Grant{Action: "run"})
	f.expect(f.as(runner, "POST", triggerPath(f, "new-backend", "/enable"), nil), http.StatusOK, "")
	f.expect(f.as(runner, "POST", triggerPath(f, "new-backend", "/pause"), nil), http.StatusOK, "")
	f.lister.set(errors.New("registry unreachable"))
	rec := f.as(runner, "POST", triggerPath(f, "new-backend", "/resume"), nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(messageOf(rec), "registry unreachable") {
		t.Fatalf("status %d, %s", rec.Code, rec.Body)
	}
	if got := decodeObject(t, f.as(runner, "GET", triggerPath(f, "new-backend", ""), nil)); got["state"] != "paused" {
		t.Errorf("state after a refused resume = %v, want paused", got["state"])
	}
}

func TestSwitchingOnIsRefusedWhenTheVersionsCannotBeListed(t *testing.T) {
	f := newWebhookFixture(t)
	f.unswitched()
	f.lister.set(errors.New("registry unreachable"))
	runner := f.userWith("runner", store.Grant{Action: "run"})
	rec := f.as(runner, "POST", triggerPath(f, "new-backend", "/enable"), nil)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(messageOf(rec), "registry unreachable") {
		t.Fatalf("status %d, %s", rec.Code, rec.Body)
	}
	got := decodeObject(t, f.as(runner, "GET", triggerPath(f, "new-backend", ""), nil))
	if got["state"] != "off" {
		t.Errorf("trigger after a refused switch on = %v, want off", got["state"])
	}
	if slices.Contains(f.auditActions(), "trigger.enable") {
		t.Errorf("a refused switch on was audited: %v", f.auditActions())
	}
}

func TestAWebhookCannotBeSwitchedOnWithoutItsSecret(t *testing.T) {
	f := newWebhookFixture(t)
	f.unswitched()
	f.exec("DELETE FROM secrets WHERE name = $1", webhookSecretName)
	runner := f.userWith("runner", store.Grant{Action: "run"})
	rec := f.as(runner, "POST", triggerPath(f, "from-pipeline", "/enable"), nil)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(messageOf(rec), webhookSecretName) {
		t.Errorf("status %d, %s", rec.Code, rec.Body)
	}
	if rec := f.as(runner, "POST", triggerPath(f, "new-backend", "/enable"), nil); rec.Code != http.StatusOK {
		t.Errorf("a new-version trigger needs no secret: %d", rec.Code)
	}
	if rec := f.as(runner, "POST", triggerPath(f, "nope", "/enable"), nil); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown trigger = %d", rec.Code)
	}
}

func TestOnlyTheOwnerOrAManagerSwitchesOffPausesAndResumes(t *testing.T) {
	f := newWebhookFixture(t)
	f.unswitched()
	owner := f.userWith("owner2", store.Grant{Action: "run"})
	f.expect(f.as(owner, "POST", triggerPath(f, "new-backend", "/enable"), nil), http.StatusOK, "")
	bystander := f.userWith("bystander", store.Grant{Action: "run"})
	for _, action := range []string{"/disable", "/pause", "/resume"} {
		if rec := f.as(bystander, "POST", triggerPath(f, "new-backend", action), nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s by a bystander = %d", action, rec.Code)
		}
	}
	manager := f.userWith("manager", store.Grant{Action: "manage_schedules"})
	paused := decodeObject(t, f.as(manager, "POST", triggerPath(f, "new-backend", "/pause"), nil))
	if paused["state"] != "paused" {
		t.Fatalf("paused = %v", paused)
	}
	resumed := decodeObject(t, f.as(owner, "POST", triggerPath(f, "new-backend", "/resume"), nil))
	if resumed["state"] != "active" {
		t.Fatalf("resumed = %v", resumed)
	}
	off := decodeObject(t, f.as(owner, "POST", triggerPath(f, "new-backend", "/disable"), nil))
	if off["state"] != "off" || !strings.Contains(fmt.Sprint(off["off_reason"]), "owner2") {
		t.Fatalf("off = %v", off)
	}
	if rec := f.as(owner, "POST", triggerPath(f, "new-backend", "/resume"), nil); rec.Code != http.StatusConflict {
		t.Errorf("resuming an off trigger = %d, want 409", rec.Code)
	}
	for _, want := range []string{"trigger.enable", "trigger.pause", "trigger.resume", "trigger.disable"} {
		if !slices.Contains(f.auditActions(), want) {
			t.Errorf("audit lacks %s: %v", want, f.auditActions())
		}
	}
}

func TestATriggerWhoseFileChangedShowsOffEvenBeforeTheSyncGetsToIt(t *testing.T) {
	f := newWebhookFixture(t)
	f.exec("UPDATE triggers SET definition = 'an older definition' WHERE id = $1", f.hookID)
	rec := f.as(f.userWith("plain"), "GET", triggerPath(f, "from-pipeline", ""), nil)
	got := decodeObject(t, rec)
	if got["state"] != "off" || !strings.Contains(fmt.Sprint(got["off_reason"]), "definition changed") {
		t.Errorf("trigger = %v", got)
	}
	if _, err := store.GetTrigger(context.Background(), f.pool, f.hookID); err != nil {
		t.Fatal(err)
	}
}

// Their triggers start runs as them, so disabling the owner stops them like it stops their schedules.
func TestDisablingTheOwnerPausesTheirTriggersAndAuditsEach(t *testing.T) {
	f := newWebhookFixture(t)
	f.expect(f.asAdmin("PATCH", fmt.Sprintf("/api/v1/admin/users/%d", f.ownerID), map[string]any{"disabled": true}), http.StatusOK, "")
	for _, id := range []int64{f.hookID, f.newVersionID} {
		got, err := store.GetTrigger(context.Background(), f.pool, id)
		if err != nil || got.State != "paused" || got.PauseReason != "owner disabled" {
			t.Errorf("trigger %d = %q %q, %v; want paused with reason owner disabled", id, got.State, got.PauseReason, err)
		}
	}
	if rec := f.fire(hookRequest{body: goodBody}); rec.Code != http.StatusConflict || f.runs() != 0 {
		t.Errorf("a paused webhook = %d, runs %d", rec.Code, f.runs())
	}
	pauses := 0
	for _, e := range f.auditEntries() {
		if e.Action == "trigger.pause" && e.ActorID == nil {
			pauses++
		}
	}
	if pauses != 2 {
		t.Errorf("%d trigger.pause entries, want one per trigger", pauses)
	}
}
