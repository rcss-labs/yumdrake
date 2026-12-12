//go:build integration

package digest

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/migrateddb"
)

const team = "#team"

var (
	periodFrom = time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	periodTo   = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
)

func hours(h int) time.Time { return periodFrom.Add(time.Duration(h) * time.Hour) }

type factsFixture struct {
	t                                 *testing.T
	pool                              *pgxpool.Pool
	userID, folderID, sourceID, snaID int64
}

func newFactsFixture(t *testing.T) *factsFixture {
	t.Helper()
	ctx := context.Background()
	pool, err := db.Open(ctx, migrateddb.New(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	user, err := store.CreateLocalUser(ctx, pool, "dana@example.com", "Dana", "local", "")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	folder, err := store.CreateFolder(ctx, pool, "folder")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	source, err := store.CreateJobSource(ctx, pool, store.JobSource{FolderID: folder.ID, Repo: "acme/jobs", Branch: "main", Path: "deploy.yaml"})
	if err != nil {
		t.Fatalf("CreateJobSource: %v", err)
	}
	inventory, err := json.Marshal(spec.Inventory{Environments: []spec.Environment{{Name: "prod-eu", Label: "prod"}}})
	if err != nil {
		t.Fatalf("marshal inventory: %v", err)
	}
	snapshot, err := store.ActivateSnapshot(ctx, pool, "inv1", inventory, nil, periodTo)
	if err != nil {
		t.Fatalf("ActivateSnapshot: %v", err)
	}
	return &factsFixture{t: t, pool: pool, userID: user.ID, folderID: folder.ID, sourceID: source.ID, snaID: snapshot.ID}
}

// seedLeg is one leg of a seeded run. kind "" is a step leg of the step name.
type seedLeg struct {
	kind, step, use, service, state, reason string
	dur                                     time.Duration
	try                                     int
}

// seedRun is a run in a final state. finished is also its start minus ten
// minutes; the zero channel is the team's.
type seedRun struct {
	kind, state, channel, job, title, endReason, label string
	finished                                           time.Time
	legs                                               []seedLeg
}

func (f *factsFixture) add(s seedRun) int64 {
	f.t.Helper()
	if s.kind == "" {
		s.kind = "deploy"
	}
	if s.channel == "" {
		s.channel = team
	}
	if s.job == "" {
		s.job = "deploy-api"
	}
	if s.label == "" {
		s.label = "prod"
	}
	snapshot, err := json.Marshal(spec.Job{
		ID: s.job, Title: s.title, SlackChannel: s.channel,
		Groups: []spec.Group{{ID: "g", Label: "Backend", Services: []string{"api", "web"}}},
	})
	if err != nil {
		f.t.Fatalf("marshal job: %v", err)
	}
	selection, err := json.Marshal(engine.Selection{"g": {Version: "v1.2", Services: map[string]string{"api": "", "web": ""}}})
	if err != nil {
		f.t.Fatalf("marshal selection: %v", err)
	}
	started := s.finished.Add(-10 * time.Minute)
	var steps []store.RunStep
	var legs []store.Leg
	for _, l := range s.legs {
		leg := store.Leg{Kind: "step", Service: l.service, State: l.state, Try: l.try, FailureShort: l.reason}
		if l.kind == "revalidate" {
			leg.Kind = "revalidate"
		} else {
			idx := int64(len(steps))
			name := l.step
			if name == "" {
				name = l.use
			}
			steps = append(steps, store.RunStep{Name: name, Use: l.use, Position: int(idx), Needs: []byte(`[]`), Phase: store.PhaseRun})
			leg.StepID = &idx
		}
		if l.dur > 0 {
			end := started.Add(l.dur)
			leg.StartedAt, leg.FinishedAt = &started, &end
		}
		legs = append(legs, leg)
	}
	run, err := store.InsertRun(context.Background(), f.pool, store.Run{
		Kind: s.kind, JobSourceID: f.sourceID, JobID: s.job, JobSnapshot: snapshot, InventorySnapshotID: f.snaID,
		Inputs: []byte(`{}`), Environment: "prod-eu", Label: s.label, FolderID: f.folderID, Selection: selection,
		State: "planned", RequestedBy: f.userID, Via: "web", CreatedAt: started,
	}, steps, legs)
	if err != nil {
		f.t.Fatalf("InsertRun: %v", err)
	}
	if _, err := f.pool.Exec(context.Background(),
		`UPDATE runs SET state = $2, started_at = $3, finished_at = $4, end_reason = $5, state_changed_at = $4 WHERE id = $1`,
		run.ID, s.state, started, s.finished, s.endReason); err != nil {
		f.t.Fatalf("set run state: %v", err)
	}
	return run.ID
}

func (f *factsFixture) facts() Facts {
	f.t.Helper()
	got, err := LoadFacts(context.Background(), f.pool, team, periodFrom, periodTo)
	if err != nil {
		f.t.Fatalf("LoadFacts: %v", err)
	}
	return got
}

func runIDs(facts []RunFact) []int64 {
	ids := []int64{}
	for _, r := range facts {
		ids = append(ids, r.RunID)
	}
	return ids
}

func TestLoadFactsSortsTheTeamsRuns(t *testing.T) {
	f := newFactsFixture(t)
	oldShip := f.add(seedRun{state: "succeeded", finished: hours(10), title: "Deploy API"})
	newShip := f.add(seedRun{state: "succeeded", finished: hours(50), title: "Deploy API"})
	failed := f.add(seedRun{state: "failed", finished: hours(30), title: "Deploy API", endReason: "a step failed", legs: []seedLeg{
		{use: "verify", step: "verify", service: "api", state: "succeeded"},
		{use: "deploy", step: "deploy", service: "api", state: "failed", reason: "health check timed out"},
		{use: "deploy", step: "deploy", service: "web", state: "failed", reason: "later"},
	}})
	partial := f.add(seedRun{state: "partially_succeeded", finished: hours(40), job: "deploy-web", legs: []seedLeg{
		{use: "run-code", step: "notify", state: "failed", reason: "exit 1"},
	}})
	restore := f.add(seedRun{kind: "restore", state: "failed", finished: hours(20), endReason: "gave up", legs: []seedLeg{
		{use: "restore", step: "restore", service: "api", state: "failed", reason: "no backup"},
	}})
	f.add(seedRun{state: "succeeded", channel: "#other", finished: hours(25)})
	f.add(seedRun{state: "succeeded", finished: periodFrom.Add(-time.Second)})
	f.add(seedRun{state: "succeeded", finished: periodTo})
	f.add(seedRun{state: "cancelled", finished: hours(26)})

	got := f.facts()
	if got.Channel != team || !got.From.Equal(periodFrom) || !got.To.Equal(periodTo) {
		t.Errorf("Channel, From, To = %q, %v, %v", got.Channel, got.From, got.To)
	}
	if want := []int64{newShip, oldShip}; !reflect.DeepEqual(runIDs(got.Shipped), want) {
		t.Errorf("Shipped = %v, want %v", runIDs(got.Shipped), want)
	}
	if want := []int64{partial, failed}; !reflect.DeepEqual(runIDs(got.Failed), want) {
		t.Errorf("Failed = %v, want %v", runIDs(got.Failed), want)
	}
	if want := []int64{restore}; !reflect.DeepEqual(runIDs(got.Restores), want) {
		t.Errorf("Restores = %v, want %v", runIDs(got.Restores), want)
	}
	if got.Failed[1].Reason != "deploy api: health check timed out" {
		t.Errorf("failed Reason = %q", got.Failed[1].Reason)
	}
	if got.Failed[0].Reason != "notify: exit 1" || got.Failed[0].State != "partially_succeeded" || got.Failed[0].Job != "deploy-web" {
		t.Errorf("partial run = %+v, want reason %q and the job id as job", got.Failed[0], "notify: exit 1")
	}
	if got.Restores[0].Reason != "restore api: no backup" {
		t.Errorf("restore Reason = %q", got.Restores[0].Reason)
	}
	ship := got.Shipped[0]
	if ship.Reason != "" || ship.Job != "Deploy API" || ship.Environment != "prod-eu" || ship.Label != "prod" ||
		ship.State != "succeeded" || ship.Versions != "Backend v1.2 (2)" || !ship.FinishedAt.Equal(hours(50)) {
		t.Errorf("shipped run = %+v", ship)
	}
}

func TestLoadFactsUsesEndReasonWithoutAFailedLeg(t *testing.T) {
	f := newFactsFixture(t)
	f.add(seedRun{state: "failed", finished: hours(5), endReason: "the targets could not be re-checked", legs: []seedLeg{
		{kind: "revalidate", state: "failed", reason: "could not re-check the targets"},
	}})
	got := f.facts()
	if len(got.Failed) != 1 || got.Failed[0].Reason != "the targets could not be re-checked" {
		t.Errorf("Failed = %+v, want the end reason", got.Failed)
	}
}

func TestLoadFactsFindsDrift(t *testing.T) {
	f := newFactsFixture(t)
	older := f.add(seedRun{state: "invalidated", finished: hours(10), title: "Deploy API", legs: []seedLeg{
		{kind: "revalidate", state: "failed", reason: engine.RevalidateDriftReason, dur: time.Minute},
	}})
	newer := f.add(seedRun{state: "invalidated", finished: hours(60), title: "Deploy API", legs: []seedLeg{
		{kind: "revalidate", state: "failed", reason: engine.RevalidateDriftReason, dur: time.Minute},
	}})
	f.add(seedRun{state: "failed", finished: hours(70), legs: []seedLeg{
		{kind: "revalidate", state: "failed", reason: "could not re-check the targets: throttled", dur: time.Minute},
	}})
	f.add(seedRun{state: "invalidated", channel: "#other", finished: hours(65), legs: []seedLeg{
		{kind: "revalidate", state: "failed", reason: engine.RevalidateDriftReason, dur: time.Minute},
	}})

	got := f.facts()
	if len(got.Drift) != 2 || got.Drift[0].RunID != newer || got.Drift[1].RunID != older {
		t.Fatalf("Drift = %+v, want runs %d then %d", got.Drift, newer, older)
	}
	d := got.Drift[0]
	if d.Job != "Deploy API" || d.Environment != "prod-eu" || d.Label != "prod" || d.Service != "" ||
		!d.At.Equal(hours(60).Add(-10*time.Minute).Add(time.Minute)) {
		t.Errorf("drift = %+v", d)
	}
}

func TestLoadFactsListsSlowAndFlakySteps(t *testing.T) {
	f := newFactsFixture(t)
	// Step health counts whole UTC days: these runs are on 15 November, inside it.
	for i, service := range []string{"a", "b", "c", "d"} {
		f.add(seedRun{state: "succeeded", finished: hours(50 + i), legs: []seedLeg{
			{use: "verify", service: service, state: "succeeded", dur: time.Duration(10+i*10) * time.Second},
		}})
	}
	// A leg that failed, then passed on a later try, is flaky.
	f.add(seedRun{state: "succeeded", finished: hours(60), legs: []seedLeg{
		{use: "deploy", service: "api", state: "succeeded", try: 2, dur: 5 * time.Second},
	}})
	// Another channel's slow step is not the team's.
	f.add(seedRun{state: "succeeded", channel: "#other", finished: hours(61), legs: []seedLeg{
		{use: "verify", service: "elsewhere", state: "succeeded", dur: time.Hour},
	}})

	got := f.facts()
	if len(got.SlowSteps) != MaxSteps {
		t.Fatalf("SlowSteps = %+v, want %d", got.SlowSteps, MaxSteps)
	}
	for i, wantService := range []string{"d", "c", "b"} {
		if got.SlowSteps[i].Use != "verify" || got.SlowSteps[i].Service != wantService {
			t.Errorf("SlowSteps[%d] = %+v, want verify %s", i, got.SlowSteps[i], wantService)
		}
	}
	if got.SlowSteps[0].P90 != 40*time.Second || got.SlowSteps[0].Attempts != 1 {
		t.Errorf("slowest = %+v, want p90 40s and one attempt", got.SlowSteps[0])
	}
	if len(got.FlakySteps) != 1 {
		t.Fatalf("FlakySteps = %+v, want one", got.FlakySteps)
	}
	flaky := got.FlakySteps[0]
	if flaky.Use != "deploy" || flaky.Service != "api" || flaky.Attempts != 2 || flaky.FailedAttempts != 1 || flaky.PassedOnRetry != 1 {
		t.Errorf("flaky = %+v", flaky)
	}
}

func TestLoadFactsListsOnlyRestoresThatRan(t *testing.T) {
	f := newFactsFixture(t)
	ran := f.add(seedRun{kind: "restore", state: "succeeded", finished: hours(10)})
	for i, state := range []string{"rejected", "expired", "invalidated"} {
		f.add(seedRun{kind: "restore", state: state, finished: hours(20 + i)})
	}
	if got := runIDs(f.facts().Restores); !reflect.DeepEqual(got, []int64{ran}) {
		t.Errorf("Restores = %v, want only the restore that ran, %d", got, ran)
	}
}

func TestLoadFactsListsANeedsReconciliationRunUnderFailed(t *testing.T) {
	f := newFactsFixture(t)
	id := f.add(seedRun{state: "needs_reconciliation", finished: hours(10), endReason: "the outcome is unknown"})
	got := f.facts()
	if len(got.Failed) != 1 || got.Failed[0].RunID != id || got.Failed[0].State != "needs_reconciliation" ||
		got.Failed[0].Reason != "the outcome is unknown" {
		t.Errorf("Failed = %+v, want run %d with its end reason", got.Failed, id)
	}
	if len(got.Shipped) != 0 {
		t.Errorf("Shipped = %+v, want none", got.Shipped)
	}
}

func TestLoadFactsKeepsTheLabelsOfRunsOnlyStepHealthCounts(t *testing.T) {
	f := newFactsFixture(t)
	// A cancelled run is in no list, but step health counts its legs.
	f.add(seedRun{state: "cancelled", label: "staging", finished: hours(50), legs: []seedLeg{
		{use: "deploy", service: "api", state: "succeeded", dur: 5 * time.Second},
	}})
	// A run of another team does not leak its label.
	f.add(seedRun{state: "cancelled", channel: "#other", label: "secret", finished: hours(51), legs: []seedLeg{
		{use: "deploy", service: "api", state: "succeeded", dur: 5 * time.Second},
	}})
	got := f.facts()
	if !reflect.DeepEqual(got.StepLabels, []string{"staging"}) {
		t.Errorf("StepLabels = %v, want [staging]", got.StepLabels)
	}
	if !reflect.DeepEqual(got.Labels(), []string{"staging"}) {
		t.Errorf("Labels() = %v, want [staging]", got.Labels())
	}
}

func TestLoadFactsQuietWeekIsEmpty(t *testing.T) {
	f := newFactsFixture(t)
	f.add(seedRun{state: "succeeded", channel: "#other", finished: hours(10)})
	f.add(seedRun{state: "succeeded", finished: periodFrom.Add(-time.Hour)})
	got := f.facts()
	if !got.Empty() {
		t.Errorf("Facts = %+v, want empty", got)
	}
	if got.Channel != team || fmt.Sprint(got.From) != fmt.Sprint(periodFrom) {
		t.Errorf("Channel, From = %q, %v", got.Channel, got.From)
	}
}
