//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/schedule"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const scheduleSelectionJSON = `{"g":{"version":"1.0","services":{"s1":""}}}`

// saveSchedule stores an active weekly schedule (every day at 03:00 UTC) owned
// by owner that was due the given time ago (negative: due in the future).
func (h *harness) saveSchedule(owner auth.Principal, name string, dueAgo time.Duration, mutate ...func(*store.Schedule)) store.Schedule {
	h.t.Helper()
	due := h.clock.Now().Add(-dueAgo)
	s := store.Schedule{
		Name: name, JobSourceID: h.sourceID, Environment: testEnvironment, Selection: []byte(scheduleSelectionJSON),
		Kind: "weekly", Weekdays: []int{0, 1, 2, 3, 4, 5, 6}, LocalTime: "03:00", Timezone: "UTC",
		State: "active", OwnerID: owner.UserID, NextFireAt: &due,
	}
	for _, m := range mutate {
		m(&s)
	}
	created, err := store.CreateSchedule(context.Background(), h.pool, s)
	if err != nil {
		h.t.Fatalf("CreateSchedule: %v", err)
	}
	return created
}

func asOnce(s *store.Schedule) {
	at := *s.NextFireAt
	s.Kind, s.Weekdays, s.LocalTime, s.OnceAt = "once", nil, "", &at
}

func (h *harness) fire() {
	h.t.Helper()
	if err := h.eng.FireDueSchedules(context.Background()); err != nil {
		h.t.Fatalf("FireDueSchedules: %v", err)
	}
}

func (h *harness) schedule(id int64) store.Schedule {
	h.t.Helper()
	s, err := store.GetSchedule(context.Background(), h.pool, id)
	if err != nil {
		h.t.Fatalf("GetSchedule: %v", err)
	}
	return s
}

func (h *harness) firings(id int64) []store.ScheduleFiring {
	h.t.Helper()
	f, err := store.ListFirings(context.Background(), h.pool, id, 50)
	if err != nil {
		h.t.Fatalf("ListFirings: %v", err)
	}
	return f
}

// runCount is the number of runs that exist, whoever made them.
func (h *harness) runCount() int {
	h.t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), "SELECT count(*) FROM runs").Scan(&n); err != nil {
		h.t.Fatalf("count runs: %v", err)
	}
	return n
}

func (h *harness) refusalNotifications() []string {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), "SELECT channel, payload FROM notifications WHERE kind = 'schedule_refused' ORDER BY id")
	if err != nil {
		h.t.Fatalf("query notifications: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var channel string
		var payload []byte
		if err := rows.Scan(&channel, &payload); err != nil {
			h.t.Fatalf("scan: %v", err)
		}
		var body struct{ Text string }
		if err := json.Unmarshal(payload, &body); err != nil {
			h.t.Fatalf("payload: %v", err)
		}
		out = append(out, channel+": "+body.Text)
	}
	return out
}

func (h *harness) expectRefused(s store.Schedule, reasonContains string) store.ScheduleFiring {
	h.t.Helper()
	f := h.firings(s.ID)
	if len(f) != 1 || f[0].Outcome != "refused" || f[0].RunID != nil || !strings.Contains(f[0].Reason, reasonContains) {
		h.t.Fatalf("firings = %+v, want one refused firing whose reason contains %q", f, reasonContains)
	}
	if got := h.runCount(); got != 0 {
		h.t.Fatalf("%d runs exist after a refused firing, want 0", got)
	}
	got := h.schedule(s.ID)
	if got.NextFireAt == nil || !got.NextFireAt.After(h.clock.Now()) {
		h.t.Fatalf("next_fire_at = %v after a refused firing, want a future time (not due again)", got.NextFireAt)
	}
	return f[0]
}

func TestDueWeeklyScheduleCreatesAnOrdinaryRunAsItsOwner(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	s := h.saveSchedule(h.starter, "Nightly", time.Minute)
	now := h.clock.Now()

	h.fire()

	got := h.schedule(s.ID)
	firings := h.firings(s.ID)
	if len(firings) != 1 || firings[0].Outcome != "created" || firings[0].RunID == nil {
		t.Fatalf("firings = %+v, want one created firing with a run", firings)
	}
	run := h.run(*firings[0].RunID)
	if run.Via != "schedule" || run.RequestedBy != h.starter.UserID || run.ScheduleID == nil || *run.ScheduleID != s.ID || !run.AutoStart {
		t.Errorf("run = via %q requested_by %d schedule_id %v auto_start %v; want schedule, the owner, the schedule, auto start",
			run.Via, run.RequestedBy, run.ScheduleID, run.AutoStart)
	}
	if got.LastRunID == nil || *got.LastRunID != run.ID || got.State != "active" {
		t.Errorf("schedule after firing: last_run_id %v state %q", got.LastRunID, got.State)
	}
	want, ok := schedule.Timing{Kind: "weekly", Weekdays: []time.Weekday{0, 1, 2, 3, 4, 5, 6}, LocalTime: "03:00", Timezone: "UTC"}.Next(now)
	if !ok || got.NextFireAt == nil || !got.NextFireAt.Equal(want) {
		t.Errorf("next_fire_at = %v, want %v (the next 03:00 after now)", got.NextFireAt, want)
	}
	if !firings[0].DueAt.Equal(now.Add(-time.Minute)) || !firings[0].FiredAt.Equal(now) {
		t.Errorf("firing times due %v fired %v", firings[0].DueAt, firings[0].FiredAt)
	}

	fire := h.audits("schedule.fire")
	if len(fire) != 1 || fire[0].ActorID != nil || fire[0].TargetType != "schedule" || fire[0].TargetID != fmt.Sprint(s.ID) {
		t.Fatalf("schedule.fire audit = %+v, want one system entry for the schedule", fire)
	}
	if d := detailOf(t, fire[0]); d["outcome"] != "created" || d["run_id"] != float64(run.ID) || d["schedule_id"] != float64(s.ID) {
		t.Errorf("schedule.fire detail = %v", d)
	}
	created := h.audits("run.create")
	if len(created) != 1 || created[0].ActorID == nil || *created[0].ActorID != h.starter.UserID {
		t.Fatalf("run.create audit = %+v, want the owner as actor", created)
	}
	if d := detailOf(t, created[0]); d["schedule"] != "Nightly" || d["via"] != "schedule" {
		t.Errorf("run.create detail = %v, want the schedule named", d)
	}
	// An ordinary run: it plans, then starts by itself.
	h.advance(run.ID)
	h.resolved(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "queued")
}

// withEnvFiles activates an inventory in which every service reads an env file
// (the harness's services read none), so a config branch has something to choose.
func (h *harness) withEnvFiles() {
	h.t.Helper()
	var inv spec.Inventory
	if err := json.Unmarshal(h.snapshot.Inventory, &inv); err != nil {
		h.t.Fatal(err)
	}
	for name, service := range inv.Services {
		env := service.Environments[testEnvironment]
		env.EnvFiles = []spec.EnvFile{{Name: "env", Destination: fmt.Sprintf("s3://cfg/staging/%s.env", name)}}
		service.Environments[testEnvironment] = env
	}
	raw, err := json.Marshal(inv)
	if err != nil {
		h.t.Fatal(err)
	}
	snapshot, err := store.ActivateSnapshot(context.Background(), h.pool, "invcommit-env", raw, nil, h.clock.Now())
	if err != nil {
		h.t.Fatalf("ActivateSnapshot: %v", err)
	}
	h.snapshot = snapshot
}

const scheduleBranchSelectionJSON = `{"g":{"version":"1.0","config_branch":"hotfix/env","services":{"s1":""}}}`

func withConfigBranchSelection(s *store.Schedule) { s.Selection = []byte(scheduleBranchSelectionJSON) }

// A firing plans its run with the branch the schedule stored: the run's
// selection, which the resolve leg reads its env files by, carries it.
func TestDueScheduleWithAConfigBranchCreatesARunThatPlansWithIt(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.withEnvFiles()
	s := h.saveSchedule(h.starter, "Hotfix env", time.Minute, withConfigBranchSelection)

	h.fire()

	firings := h.firings(s.ID)
	if len(firings) != 1 || firings[0].Outcome != "created" || firings[0].RunID == nil {
		t.Fatalf("firings = %+v, want one created firing with a run", firings)
	}
	var sel Selection // the run stores the engine's own shape, as the resolve leg reads it
	if err := json.Unmarshal(h.run(*firings[0].RunID).Selection, &sel); err != nil {
		t.Fatal(err)
	}
	if sel["g"].ConfigBranch != "hotfix/env" || sel["g"].Version != "1.0" {
		t.Errorf("run selection = %+v, want version 1.0 and config branch hotfix/env", sel["g"])
	}
}

// The inventory can change after a schedule is saved. A firing whose branch no
// longer has an env file to choose for is refused with the reason, not run
// and not a crash.
func TestDueScheduleWithAConfigBranchIsRefusedWhenTheServiceNoLongerReadsEnvFiles(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.withEnvFiles()
	s := h.saveSchedule(h.starter, "Hotfix env", time.Minute, withConfigBranchSelection)

	var inv spec.Inventory
	if err := json.Unmarshal(h.snapshot.Inventory, &inv); err != nil {
		t.Fatal(err)
	}
	env := inv.Services["s1"].Environments[testEnvironment]
	env.EnvFiles = nil
	inv.Services["s1"].Environments[testEnvironment] = env
	raw, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ActivateSnapshot(context.Background(), h.pool, "invcommit-no-env", raw, nil, h.clock.Now()); err != nil {
		t.Fatalf("ActivateSnapshot: %v", err)
	}

	h.fire()

	h.expectRefused(s, `group "g" reads no env files in environment "staging", so config_branch has nothing to choose`)
}

func TestDueOneOffScheduleFiresOnceAndIsDone(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	s := h.saveSchedule(h.starter, "Once", time.Minute, asOnce)

	h.fire()

	got := h.schedule(s.ID)
	if got.State != "done" || got.NextFireAt != nil {
		t.Errorf("one-off after firing: state %q next %v, want done and no next time", got.State, got.NextFireAt)
	}
	if f := h.firings(s.ID); len(f) != 1 || f[0].Outcome != "created" {
		t.Errorf("firings = %+v", f)
	}
	h.fire()
	if h.runCount() != 1 {
		t.Errorf("%d runs after a second sweep, want 1", h.runCount())
	}
}

func TestScheduleMoreThanTenMinutesLateIsMissedNotCreated(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	late := h.saveSchedule(h.starter, "Late", 11*time.Minute)
	edge := h.saveSchedule(h.starterApprover, "Edge", schedule.MissedAfter)

	h.fire()

	f := h.firings(late.ID)
	if len(f) != 1 || f[0].Outcome != "missed" || f[0].RunID != nil || f[0].Reason == "" {
		t.Fatalf("late firings = %+v, want one missed with a reason", f)
	}
	if next := h.schedule(late.ID).NextFireAt; next == nil || !next.After(h.clock.Now()) {
		t.Errorf("a missed schedule's next_fire_at = %v, want a future time", next)
	}
	if f := h.firings(edge.ID); len(f) != 1 || f[0].Outcome != "created" {
		t.Errorf("a schedule exactly 10 minutes late: firings %+v, want created", f)
	}
}

func TestMissedOneOffIsDoneWithThatOutcome(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	s := h.saveSchedule(h.starter, "Missed once", time.Hour, asOnce)
	h.fire()
	got := h.schedule(s.ID)
	if got.State != "done" || got.NextFireAt != nil || got.LastFiring == nil || got.LastFiring.Outcome != "missed" {
		t.Errorf("missed one-off = state %q next %v last %+v", got.State, got.NextFireAt, got.LastFiring)
	}
	if h.runCount() != 0 {
		t.Errorf("a missed firing created a run")
	}
}

func TestScheduleSkipsWhileItsPreviousRunIsOpenAndFiresAfter(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	s := h.saveSchedule(h.starter, "Nightly", time.Minute)
	h.fire()
	created := h.firings(s.ID)
	if len(created) != 1 || created[0].RunID == nil {
		t.Fatalf("firings = %+v, want one created firing with a run", created)
	}
	first := *created[0].RunID

	// Due again while the first run is still open.
	h.setDue(s.ID, h.clock.Now().Add(-time.Minute))
	h.fire()
	f := h.firings(s.ID)
	if len(f) != 2 || f[0].Outcome != "skipped" || f[0].Reason != "previous run still open" || f[0].RunID != nil {
		t.Fatalf("firings = %+v, want a skipped one saying the previous run is still open", f)
	}
	if h.runCount() != 1 {
		t.Fatalf("%d runs, want 1", h.runCount())
	}
	if next := h.schedule(s.ID).NextFireAt; next == nil || !next.After(h.clock.Now()) {
		t.Errorf("next_fire_at after a skip = %v", next)
	}

	// Once the run has ended the schedule fires again.
	if err := h.eng.Cancel(context.Background(), h.starter, first); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.setDue(s.ID, h.clock.Now().Add(-time.Minute))
	h.clock.Advance(time.Second)
	h.fire()
	if f := h.firings(s.ID); len(f) != 3 || f[0].Outcome != "created" {
		t.Errorf("firings after the run ended = %+v, want a created one on top", f)
	}
}

func (h *harness) setDue(id int64, due time.Time) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(), "UPDATE schedules SET next_fire_at = $2 WHERE id = $1", id, due); err != nil {
		h.t.Fatalf("set due: %v", err)
	}
}

// Review Focus 4: the owner lost `run` after saving.
func TestOwnerWithoutRunIsRefusedAndTheScheduleStaysActive(t *testing.T) {
	for _, channel := range []string{"#deploys", ""} {
		t.Run("channel="+channel, func(t *testing.T) {
			h := newHarness(t, harnessOptions{slackChannel: channel})
			s := h.saveSchedule(h.stranger, "Nightly", time.Minute)

			h.fire()

			f := h.expectRefused(s, "no longer allowed")
			if got := h.schedule(s.ID); got.State != "active" {
				t.Errorf("state = %q, want active", got.State)
			}
			notes := h.refusalNotifications()
			if channel == "" {
				if len(notes) != 0 {
					t.Errorf("notifications %v for a job without a channel, want none", notes)
				}
				return
			}
			want := "#deploys: Scheduled run Nightly could not start: " + f.Reason
			if len(notes) != 1 || notes[0] != want {
				t.Errorf("notifications = %v, want [%q]", notes, want)
			}
		})
	}
}

func TestRefusedFiringsAreRecordedWithTheirReason(t *testing.T) {
	cases := []struct {
		name     string
		opts     harnessOptions
		arrange  func(h *harness, s *store.Schedule)
		reason   string
		sched    func(h *harness) auth.Principal
		afterFix func(h *harness)
	}{
		{
			name: "owner disabled",
			arrange: func(h *harness, s *store.Schedule) {
				if err := store.SetDisabled(context.Background(), h.pool, s.OwnerID, true); err != nil {
					h.t.Fatalf("SetDisabled: %v", err)
				}
			},
			reason: "the owner is disabled",
		},
		{
			name:    "the job needs approval since the schedule was saved",
			opts:    harnessOptions{approvalFor: []string{testLabel}},
			arrange: func(h *harness, s *store.Schedule) {},
			reason:  "This job needs approval in " + testEnvironment + ", so it cannot be scheduled.",
		},
		{
			name: "quota reached",
			opts: harnessOptions{quotas: RunQuotas{PerUser: 1, PerEnvironment: 100}},
			arrange: func(h *harness, s *store.Schedule) {
				h.create(h.starter, false, "s2")
			},
			reason: "the owner already has 1 open runs",
		},
		{
			name: "account not connected",
			arrange: func(h *harness, s *store.Schedule) {
				if _, err := h.pool.Exec(context.Background(), "DELETE FROM aws_accounts"); err != nil {
					h.t.Fatalf("disconnect: %v", err)
				}
			},
			reason: "AWS account not connected",
		},
		{
			name: "job source deleted",
			arrange: func(h *harness, s *store.Schedule) {
				for _, q := range []string{`ALTER TABLE schedules DISABLE TRIGGER ALL`, `ALTER TABLE job_sources DISABLE TRIGGER ALL`,
					`DELETE FROM job_sources`, `ALTER TABLE job_sources ENABLE TRIGGER ALL`, `ALTER TABLE schedules ENABLE TRIGGER ALL`} {
					if _, err := h.pool.Exec(context.Background(), q); err != nil {
						h.t.Fatalf("%s: %v", q, err)
					}
				}
			},
			reason: "the job no longer exists",
		},
		{
			name: "selection no longer valid",
			arrange: func(h *harness, s *store.Schedule) {
				if _, err := h.pool.Exec(context.Background(),
					`UPDATE schedules SET selection = '{"g":{"version":"1.0","services":{"gone":""}}}' WHERE id = $1`, s.ID); err != nil {
					h.t.Fatalf("update selection: %v", err)
				}
			},
			reason: "the selection is no longer valid",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, c.opts)
			s := h.saveSchedule(h.starter, "Nightly", time.Minute)
			c.arrange(h, &s)
			before := h.runCount()

			h.fire()

			// Read the row itself: a schedule whose job source is gone cannot be joined.
			var state string
			var next time.Time
			if err := h.pool.QueryRow(context.Background(), "SELECT state, next_fire_at FROM schedules WHERE id = $1", s.ID).Scan(&state, &next); err != nil {
				t.Fatalf("read schedule: %v", err)
			}
			if state != "active" || !next.After(h.clock.Now()) {
				t.Errorf("schedule after refusal: state %q next %v; want active and not due again", state, next)
			}
			f := h.firings(s.ID)
			if len(f) != 1 || f[0].Outcome != "refused" || f[0].RunID != nil || !strings.Contains(f[0].Reason, c.reason) {
				t.Fatalf("firings = %+v, want one refused firing containing %q", f, c.reason)
			}
			if h.runCount() != before {
				t.Errorf("a refused firing left a run behind")
			}
		})
	}
}

// Review Focus 1: two orchestrators sweep at once.
func TestTwoSweepsAtOnceFireADueScheduleExactlyOnce(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	s := h.saveSchedule(h.starter, "Nightly", time.Minute)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs <- h.eng.FireDueSchedules(context.Background())
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("FireDueSchedules: %v", err)
		}
	}
	if h.runCount() != 1 {
		t.Errorf("%d runs, want exactly 1", h.runCount())
	}
	if f := h.firings(s.ID); len(f) != 1 || f[0].Outcome != "created" {
		t.Errorf("firings = %+v, want exactly one created", f)
	}
}

func TestPausedAndDoneSchedulesNeverFireAndASecondSweepDoesNotRefire(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	paused := h.saveSchedule(h.starter, "Paused", time.Minute, func(s *store.Schedule) { s.State, s.PauseReason = "paused", "owner disabled" })
	done := h.saveSchedule(h.starterApprover, "Done", time.Minute, func(s *store.Schedule) { s.State, s.NextFireAt = "done", nil })
	active := h.saveSchedule(h.admin, "Active", time.Minute)

	h.fire()
	h.fire()

	if f := h.firings(paused.ID); len(f) != 0 {
		t.Errorf("a paused schedule fired: %+v", f)
	}
	if f := h.firings(done.ID); len(f) != 0 {
		t.Errorf("a done schedule fired: %+v", f)
	}
	if f := h.firings(active.ID); len(f) != 1 {
		t.Errorf("firings of the active schedule after two sweeps = %+v, want 1", f)
	}
	if h.runCount() != 1 {
		t.Errorf("%d runs, want 1", h.runCount())
	}
}

func TestSweepTickFiresDueSchedules(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	s := h.saveSchedule(h.starter, "Nightly", time.Minute)
	h.eng.sweepTick(context.Background(), nil)
	if f := h.firings(s.ID); len(f) != 1 || f[0].Outcome != "created" {
		t.Errorf("firings after a sweep tick = %+v", f)
	}
}

func TestFiredRunsWakeUpAfterTheCommit(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	s := h.saveSchedule(h.starter, "Nightly", time.Minute)
	h.fire()
	firings := h.firings(s.ID)
	if len(firings) != 1 || firings[0].RunID == nil {
		t.Fatalf("firings = %+v, want one created firing with a run", firings)
	}
	runID := *firings[0].RunID
	if !h.pub.has("runs", runID) && !h.pub.has("legs", runID) {
		t.Errorf("no wake-up was published for run %d: %v", runID, h.pub.events)
	}
}

func TestCheckSchedulableRefusesAJobThatNeedsApproval(t *testing.T) {
	h := newHarness(t, harnessOptions{approvalFor: []string{testLabel}})
	err := h.eng.CheckSchedulable(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"))
	var notSchedulable *NotSchedulableError
	if !errorsAs(err, &notSchedulable) || notSchedulable.Environment != testEnvironment {
		t.Fatalf("CheckSchedulable = %v, want NotSchedulableError for %s", err, testEnvironment)
	}
	if want := "This job needs approval in " + testEnvironment + ", so it cannot be scheduled."; err.Error() != want {
		t.Errorf("message = %q, want %q", err.Error(), want)
	}
	plain := newHarness(t, harnessOptions{})
	if err := plain.eng.CheckSchedulable(context.Background(), plain.starter, plain.sourceID, testEnvironment, selection("s1")); err != nil {
		t.Errorf("CheckSchedulable on a job without approval = %v", err)
	}
	if err := plain.eng.CheckSchedulable(context.Background(), plain.stranger, plain.sourceID, testEnvironment, selection("s1")); !errorsIs(err, ErrForbidden) {
		t.Errorf("CheckSchedulable for a person without run = %v, want ErrForbidden", err)
	}
	if err := plain.eng.CheckSchedulable(context.Background(), plain.starter, plain.sourceID, testEnvironment, selection("nope")); err == nil {
		t.Error("CheckSchedulable with a bad selection returned nil")
	}
	if got := plain.runCount(); got != 0 {
		t.Errorf("CheckSchedulable created %d runs", got)
	}
}

func TestSelectionFromScheduleJSON(t *testing.T) {
	sel, err := SelectionFromJSON([]byte(`{"g":{"version":"1.2","services":{"a":"","b":"2.0"}}}`))
	if err != nil {
		t.Fatalf("SelectionFromJSON: %v", err)
	}
	g := sel["g"]
	if g.Version != "1.2" || len(g.Services) != 2 || g.Services["b"] != "2.0" {
		t.Errorf("selection = %+v", sel)
	}
	if _, err := SelectionFromJSON([]byte(`not json`)); err == nil {
		t.Error("bad JSON accepted")
	}
}

func errorsAs(err error, target any) bool { return errors.As(err, target) }
func errorsIs(err, target error) bool     { return errors.Is(err, target) }

func detailOf(t *testing.T, e store.AuditEntry) map[string]any {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(e.Detail, &d); err != nil {
		t.Fatalf("audit detail %s: %v", e.Detail, err)
	}
	return d
}

// brokenJobSource registers a job whose stored definition cannot be decoded, as
// a database fault or a bad migration could leave it: a failure of the system,
// not a refusal the owner could fix.
func (h *harness) brokenJobSource() int64 {
	h.t.Helper()
	ctx := context.Background()
	source, err := store.CreateJobSource(ctx, h.pool, store.JobSource{FolderID: h.folderID, Repo: "acme/jobs", Branch: "main", Path: "broken.yaml"})
	if err != nil {
		h.t.Fatalf("CreateJobSource: %v", err)
	}
	if err := store.SaveJobGood(ctx, h.pool, source.ID, []byte(`{"groups":"not a list"}`), "", "broken", "Broken", "jobcommit1", h.clock.Now()); err != nil {
		h.t.Fatalf("SaveJobGood: %v", err)
	}
	if err := store.SaveJobProblems(ctx, h.pool, source.ID, nil, "jobcommit1", true, h.clock.Now()); err != nil {
		h.t.Fatalf("SaveJobProblems: %v", err)
	}
	return source.ID
}

func TestThreeDueSchedulesAllFireInOneSweep(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	var ids []int64
	for _, name := range []string{"one", "two", "three"} {
		ids = append(ids, h.saveSchedule(h.starter, name, time.Minute).ID)
	}

	h.fire()

	for _, id := range ids {
		if f := h.firings(id); len(f) != 1 || f[0].Outcome != "created" || f[0].RunID == nil {
			t.Errorf("schedule %d firings = %+v, want one created with a run", id, f)
		}
	}
	if h.runCount() != 3 {
		t.Errorf("%d runs, want 3", h.runCount())
	}
}

// A failure of the system while firing one schedule is recorded once as a
// refusal that points at the log, and does not hold up the schedules behind it
// or come back every two seconds.
func TestAHardErrorIsRefusedOnceAndDoesNotStopTheNextSchedule(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	broken := h.saveSchedule(h.starter, "Broken", 5*time.Minute, func(s *store.Schedule) { s.JobSourceID = h.brokenJobSource() })
	good := h.saveSchedule(h.starter, "Good", time.Minute)

	h.fire()

	f := h.firings(broken.ID)
	if len(f) != 1 || f[0].Outcome != "refused" || f[0].Reason != "internal error; see the orchestrator log" || f[0].RunID != nil {
		t.Fatalf("broken schedule firings = %+v, want one refused 'internal error; see the orchestrator log'", f)
	}
	if got := h.schedule(broken.ID); got.NextFireAt == nil || !got.NextFireAt.After(h.clock.Now()) {
		t.Errorf("broken schedule next_fire_at = %v, want a future time", got.NextFireAt)
	}
	if f := h.firings(good.ID); len(f) != 1 || f[0].Outcome != "created" {
		t.Errorf("the schedule behind the broken one: %+v, want created", f)
	}

	h.fire()
	if f := h.firings(broken.ID); len(f) != 1 {
		t.Errorf("the broken schedule fired %d times after two sweeps, want once", len(f))
	}
}

// failingRecordDB lets everything through except the insert of a firing record, which it refuses, counting the tries.
type failingRecordDB struct {
	store.DBTX
	attempts int
}

func (d *failingRecordDB) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := d.DBTX.Begin(ctx)
	return &failingRecordTx{Tx: tx, db: d}, err
}

type failingRecordTx struct {
	pgx.Tx
	db *failingRecordDB
}

func (t *failingRecordTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "INSERT INTO schedule_firings") {
		t.db.attempts++
		return pgconn.CommandTag{}, errors.New("cannot record the firing")
	}
	return t.Tx.Exec(ctx, sql, args...)
}

// A schedule whose firing could not be recorded stays due, but one sweep tries it once, not up to 50 times, and
// does not hold up the schedule behind it.
func TestAScheduleThatCannotBeFinishedIsTriedOncePerSweep(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	stuck := h.saveSchedule(h.starter, "Stuck", 5*time.Minute)
	db := &failingRecordDB{DBTX: h.pool}
	e := New(Deps{DB: db, Now: h.clock.Now, Publisher: h.pub, PublicURL: "https://yum.example"})

	if err := e.FireDueSchedules(context.Background()); err != nil {
		t.Fatalf("FireDueSchedules: %v", err)
	}
	if db.attempts != 1 {
		t.Errorf("the firing was recorded %d times in one sweep, want 1 attempt", db.attempts)
	}
	if got := h.schedule(stuck.ID); got.NextFireAt == nil || got.NextFireAt.After(h.clock.Now()) || len(h.firings(stuck.ID)) != 0 {
		t.Errorf("the stuck schedule is not left due: next %v firings %v", got.NextFireAt, h.firings(stuck.ID))
	}
}
