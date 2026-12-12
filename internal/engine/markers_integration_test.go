//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

var testCoralogix = &spec.Coralogix{Region: "eu1", Secret: "cx_key", Application: "shop"}

// withMarkerSetup gives the harness's job a Coralogix block, the service the
// dashboards in the test environment (a new inventory snapshot) and turns the
// metric marker on or off, all before any run is created.
func (h *harness) withMarkerSetup(coralogix *spec.Coralogix, dashboards map[string][]string, metric bool) {
	h.t.Helper()
	ctx := context.Background()
	if coralogix != nil {
		h.job.Coralogix = coralogix
		raw, err := json.Marshal(h.job)
		if err != nil {
			h.t.Fatal(err)
		}
		if _, err := store.CreateSecret(ctx, h.pool, store.Secret{Name: coralogix.Secret, Label: "cx", ARN: "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/cx-AbCdEf"}, 0, time.Now()); err != nil {
			h.t.Fatal(err)
		}
		if err := store.SaveJobGood(ctx, h.pool, h.sourceID, raw, "", h.job.ID, h.job.Title, "jobcommit2", h.clock.Now()); err != nil {
			h.t.Fatalf("SaveJobGood: %v", err)
		}
	}
	if len(dashboards) > 0 {
		var inv spec.Inventory
		if err := json.Unmarshal(h.snapshot.Inventory, &inv); err != nil {
			h.t.Fatal(err)
		}
		for service, names := range dashboards {
			env := inv.Services[service].Environments[testEnvironment]
			env.CloudWatchDashboards = names
			inv.Services[service].Environments[testEnvironment] = env
		}
		raw, err := json.Marshal(inv)
		if err != nil {
			h.t.Fatal(err)
		}
		if _, err := store.ActivateSnapshot(ctx, h.pool, "invcommit2", raw, nil, h.clock.Now()); err != nil {
			h.t.Fatalf("ActivateSnapshot: %v", err)
		}
	}
	h.eng.markerMetric = metric
}

// markerRows lists the run's marker outbox rows by kind, decoded.
func (h *harness) markerRows(runID int64) map[string]notify.MarkerRow {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `SELECT kind, payload FROM notifications WHERE run_id = $1 AND kind LIKE 'marker:%' ORDER BY id`, runID)
	if err != nil {
		h.t.Fatalf("query markers: %v", err)
	}
	defer rows.Close()
	out := map[string]notify.MarkerRow{}
	for rows.Next() {
		var kind string
		var payload []byte
		if err := rows.Scan(&kind, &payload); err != nil {
			h.t.Fatal(err)
		}
		var row notify.MarkerRow
		if err := json.Unmarshal(payload, &row); err != nil {
			h.t.Fatalf("marker payload %q: %v", payload, err)
		}
		out[kind] = row
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	return out
}

func markerKinds(rows map[string]notify.MarkerRow) []string {
	kinds := []string{}
	for kind := range rows {
		kinds = append(kinds, kind)
	}
	return kinds
}

// settleToTheEnd stands in for the runner: every step leg succeeds, except the
// config leg of each failing service, until the run is final.
func (h *harness) settleToTheEnd(runID int64, failing ...string) {
	h.t.Helper()
	for _, service := range failing {
		h.setLeg(h.stepLeg(runID, "config", service).ID, "failed")
	}
	for i := 0; i < 12; i++ {
		switch h.run(runID).State {
		case "succeeded", "partially_succeeded", "failed", "cancelled":
			return
		}
		for _, leg := range h.legs(runID) {
			if leg.Kind == "step" && leg.State == "queued" || leg.State == "ready" || leg.State == "claimed" || leg.State == "running" {
				h.setLeg(leg.ID, "succeeded")
			}
		}
		h.advance(runID)
	}
	h.t.Fatalf("run %d did not end: %s", runID, h.run(runID).State)
}

func TestFinishedDeployQueuesMarkersForUpdatedServices(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.withMarkerSetup(testCoralogix, map[string][]string{"s1": {"ops", "latency"}}, true)
	run := h.runningWithPlan("s1", "s2")
	h.settleToTheEnd(run.ID, "s2")
	finished := h.expectState(run.ID, "partially_succeeded")

	rows := h.markerRows(run.ID)
	want := []string{"marker:metric:s1", "marker:dashboard:s1:ops", "marker:dashboard:s1:latency", "marker:coralogix:s1"}
	if len(rows) != len(want) {
		t.Fatalf("marker kinds = %v, want %v", markerKinds(rows), want)
	}
	for _, kind := range want {
		row, ok := rows[kind]
		if !ok {
			t.Fatalf("marker kinds = %v, lacks %s", markerKinds(rows), kind)
		}
		m := row.Marker
		if m.Restore || m.Service != "s1" || m.Environment != testEnvironment || m.Version != "1.0" || m.JobID != "release" || m.RunID != run.ID ||
			m.RunURL != "https://yum.example/runs/"+strconv.FormatInt(run.ID, 10) || finished.FinishedAt == nil || !m.At.Equal(*finished.FinishedAt) {
			t.Errorf("%s marker = %+v", kind, m)
		}
	}
	if d := rows["marker:dashboard:s1:ops"]; d.Account != testAWSAccount || d.Dashboard != "ops" {
		t.Errorf("dashboard row = %+v", d)
	}
	if c := rows["marker:coralogix:s1"]; c.Coralogix == nil || !reflect.DeepEqual(*c.Coralogix, *testCoralogix) {
		t.Errorf("coralogix row = %+v", c)
	}
	// The failed service gets no marker, and a repeated finish adds none.
	h.advance(run.ID)
	if again := h.markerRows(run.ID); len(again) != len(want) {
		t.Errorf("after another advance the markers are %v", markerKinds(again))
	}
}

func TestFinishedRestoreQueuesRestoreMarkers(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.withMarkerSetup(nil, nil, true)
	source := h.finishedRun("succeeded", []manifest.Service{restoreService("s1")}, map[string]string{"s1": "update-service"})
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	h.advance(restore.ID)
	m := manifest.Manifest{
		RunID: restore.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount,
		InventoryCommit: "inv-commit", JobCommit: "job-commit", Services: []manifest.Service{restoreService("s1")}, Checks: []manifest.Check{},
	}
	m.ID = manifest.Identity(m)
	h.settleResolve(restore.ID, "succeeded", m)
	h.advance(restore.ID)
	if err := h.eng.Start(context.Background(), h.starter, restore.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.expectState(restore.ID, "running")
	h.pastRevalidation(restore.ID)
	h.settleToTheEnd(restore.ID)
	h.expectState(restore.ID, "succeeded")

	rows := h.markerRows(restore.ID)
	row, ok := rows["marker:metric:s1"]
	if len(rows) != 1 || !ok || !row.Marker.Restore {
		t.Fatalf("markers = %+v, want one restore metric marker", rows)
	}
}

func TestMarkersNeedNoSlackOrWebhook(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.withMarkerSetup(nil, nil, true)
	run := h.runningWithPlan("s1")
	h.settleToTheEnd(run.ID)
	h.expectState(run.ID, "succeeded")
	for _, m := range h.notifications(run.ID) {
		if !notify.IsMarkerKind(m.Kind) {
			t.Errorf("queued %q, want only markers for a job with no notify", m.Kind)
		}
	}
	if rows := h.markerRows(run.ID); len(rows) != 1 || rows["marker:metric:s1"].Target != notify.MarkerTargetMetric {
		t.Fatalf("markers = %v, want the metric marker", markerKinds(rows))
	}
}

func TestNoMarkerTargetsQueueNothing(t *testing.T) {
	h := newHarness(t, harnessOptions{slackChannel: testSlackChannel})
	h.withMarkerSetup(nil, nil, false)
	run := h.runningWithPlan("s1")
	h.settleToTheEnd(run.ID)
	h.expectState(run.ID, "succeeded")
	if rows := h.markerRows(run.ID); len(rows) != 0 {
		t.Fatalf("markers = %v, want none", markerKinds(rows))
	}
}

func TestCancelledRunQueuesNoMarkers(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.withMarkerSetup(testCoralogix, nil, true)
	run := h.runningWithPlan("s1")
	// s1 deployed before the cancel: only the run's state keeps the markers away.
	h.setLeg(h.stepLeg(run.ID, "config", "s1").ID, "succeeded")
	h.advance(run.ID)
	h.setLeg(h.stepLeg(run.ID, "deploy", "s1").ID, "succeeded")
	if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.advance(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "cancelled")
	if rows := h.markerRows(run.ID); len(rows) != 0 {
		t.Fatalf("markers = %v, want none", markerKinds(rows))
	}
}

func TestJobWithoutDeployStepsQueuesNoMarkers(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: []spec.Step{{Name: "restart", Use: "ecs-restart", Group: "g"}}})
	h.withMarkerSetup(testCoralogix, map[string][]string{"s1": {"ops"}}, true)
	// The job deploys no version, so the group takes none.
	run, err := h.eng.Create(context.Background(), h.starter, h.sourceID, testEnvironment, Selection{"g": {Services: map[string]string{"s1": ""}}}, "web", false)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	h.advance(run.ID)
	m := manifest.Manifest{
		RunID: run.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount,
		InventoryCommit: "inv-commit", JobCommit: "job-commit", Services: []manifest.Service{restoreService("s1")}, Checks: []manifest.Check{},
	}
	m.ID = manifest.Identity(m)
	h.settleResolve(run.ID, "succeeded", m)
	h.advance(run.ID)
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.expectState(run.ID, "running")
	h.pastRevalidation(run.ID)
	h.settleToTheEnd(run.ID)
	h.expectState(run.ID, "succeeded")
	if rows := h.markerRows(run.ID); len(rows) != 0 {
		t.Fatalf("markers = %v, want none for a job that deploys nothing", markerKinds(rows))
	}
}

func TestFinishingTwiceQueuesMarkersOnce(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, harnessOptions{})
	h.withMarkerSetup(testCoralogix, nil, true)
	run := h.runningWithPlan("s1")
	h.settleToTheEnd(run.ID)
	finished := h.expectState(run.ID, "succeeded")
	before := len(h.markerRows(run.ID))
	if before == 0 {
		t.Fatal("the finished run queued no markers")
	}
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := h.eng.enqueueMarkers(ctx, tx, finished, h.job, h.clock.Now()); err != nil {
		t.Fatalf("enqueueMarkers again: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if after := len(h.markerRows(run.ID)); after != before {
		t.Fatalf("markers after finishing twice = %d, want %d", after, before)
	}
}

func TestChildRunWithUndefinedCoralogixSecretIsRefused(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	child := childJob("child", "s5", "s6")
	child.Coralogix = testCoralogix
	h.addJob(child, h.folderID)
	_, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	if err == nil || !strings.Contains(err.Error(), `notify.coralogix.secret "cx_key" is not defined (Admin, Secrets)`) || !strings.Contains(err.Error(), `started by step "child"`) {
		t.Fatalf("Create = %v, want a refusal naming the secret and the step that starts the child", err)
	}
	if _, err := store.CreateSecret(ctx, h.pool, store.Secret{Name: "cx_key", Label: "cx", ARN: "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/cx-AbCdEf"}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false); err != nil {
		t.Fatalf("after defining the secret: Create = %v", err)
	}
}

func TestRunWithUndefinedCoralogixSecretIsRefused(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, harnessOptions{})
	h.job.Coralogix = testCoralogix
	raw, err := json.Marshal(h.job)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJobGood(ctx, h.pool, h.sourceID, raw, "", h.job.ID, h.job.Title, "jobcommit2", h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	_, err = h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	var refused *SelectionError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), `notify.coralogix.secret "cx_key" is not defined (Admin, Secrets)`) {
		t.Fatalf("Create = %v, want a refusal naming the secret", err)
	}
	if _, err := store.CreateSecret(ctx, h.pool, store.Secret{Name: "cx_key", Label: "cx", ARN: "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/cx-AbCdEf"}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false); err != nil {
		t.Fatalf("after defining the secret: Create = %v", err)
	}
}

var (
	testGrafana = &spec.Grafana{URL: "https://grafana.example.com", Secret: "grafana_token", DashboardUID: "api-prod"}
	testDatadog = &spec.Datadog{Site: "datadoghq.eu", Secret: "dd_key"}
)

// withGrafanaAndDatadog gives the harness's job a Grafana and a Datadog block
// and defines their secrets, all before any run is created.
func (h *harness) withGrafanaAndDatadog() {
	h.t.Helper()
	ctx := context.Background()
	h.job.Grafana = testGrafana
	h.job.Datadog = testDatadog
	raw, err := json.Marshal(h.job)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := store.CreateSecret(ctx, h.pool, store.Secret{Name: testGrafana.Secret, Label: "grafana", ARN: "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/grafana-AbCdEf"}, 0, time.Now()); err != nil {
		h.t.Fatal(err)
	}
	if _, err := store.CreateSecret(ctx, h.pool, store.Secret{Name: testDatadog.Secret, Label: "datadog", ARN: "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/dd-AbCdEf"}, 0, time.Now()); err != nil {
		h.t.Fatal(err)
	}
	if err := store.SaveJobGood(ctx, h.pool, h.sourceID, raw, "", h.job.ID, h.job.Title, "jobcommit2", h.clock.Now()); err != nil {
		h.t.Fatalf("SaveJobGood: %v", err)
	}
}

func TestFinishedDeployQueuesGrafanaAndDatadogMarkers(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.withGrafanaAndDatadog()
	h.withMarkerSetup(nil, nil, true)
	run := h.runningWithPlan("s1")
	h.settleToTheEnd(run.ID)
	h.expectState(run.ID, "succeeded")

	rows := h.markerRows(run.ID)
	want := []string{"marker:metric:s1", "marker:grafana:s1", "marker:datadog:s1"}
	if len(rows) != len(want) {
		t.Fatalf("marker kinds = %v, want %v", markerKinds(rows), want)
	}
	for _, kind := range want {
		if _, ok := rows[kind]; !ok {
			t.Fatalf("marker kinds = %v, lacks %s", markerKinds(rows), kind)
		}
	}
	if g := rows["marker:grafana:s1"]; g.Grafana == nil || !reflect.DeepEqual(*g.Grafana, *testGrafana) {
		t.Errorf("grafana row = %+v", g)
	}
	if d := rows["marker:datadog:s1"]; d.Datadog == nil || !reflect.DeepEqual(*d.Datadog, *testDatadog) {
		t.Errorf("datadog row = %+v", d)
	}
}

func TestFinishedRestoreQueuesGrafanaAndDatadogRestoreMarkers(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.withGrafanaAndDatadog()
	h.withMarkerSetup(nil, nil, true)
	source := h.finishedRun("succeeded", []manifest.Service{restoreService("s1")}, map[string]string{"s1": "update-service"})
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	h.advance(restore.ID)
	m := manifest.Manifest{
		RunID: restore.ID, Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount,
		InventoryCommit: "inv-commit", JobCommit: "job-commit", Services: []manifest.Service{restoreService("s1")}, Checks: []manifest.Check{},
	}
	m.ID = manifest.Identity(m)
	h.settleResolve(restore.ID, "succeeded", m)
	h.advance(restore.ID)
	if err := h.eng.Start(context.Background(), h.starter, restore.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.expectState(restore.ID, "running")
	h.pastRevalidation(restore.ID)
	h.settleToTheEnd(restore.ID)
	h.expectState(restore.ID, "succeeded")

	rows := h.markerRows(restore.ID)
	want := []string{"marker:metric:s1", "marker:grafana:s1", "marker:datadog:s1"}
	if len(rows) != len(want) {
		t.Fatalf("marker kinds = %v, want %v", markerKinds(rows), want)
	}
	for _, kind := range want {
		row, ok := rows[kind]
		if !ok || !row.Marker.Restore {
			t.Errorf("%s = %+v, want a restore marker", kind, row)
		}
	}
}

func TestRunWithUndefinedGrafanaSecretIsRefused(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, harnessOptions{})
	h.job.Grafana = testGrafana
	raw, err := json.Marshal(h.job)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJobGood(ctx, h.pool, h.sourceID, raw, "", h.job.ID, h.job.Title, "jobcommit2", h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	_, err = h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	var refused *SelectionError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), `notify.grafana.secret "grafana_token" is not defined (Admin, Secrets)`) {
		t.Fatalf("Create = %v, want a refusal naming the secret", err)
	}
	if _, err := store.CreateSecret(ctx, h.pool, store.Secret{Name: "grafana_token", Label: "grafana", ARN: "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/grafana-AbCdEf"}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false); err != nil {
		t.Fatalf("after defining the secret: Create = %v", err)
	}
}

func TestRunWithUndefinedDatadogSecretIsRefused(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, harnessOptions{})
	h.job.Datadog = testDatadog
	raw, err := json.Marshal(h.job)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveJobGood(ctx, h.pool, h.sourceID, raw, "", h.job.ID, h.job.Title, "jobcommit2", h.clock.Now()); err != nil {
		t.Fatal(err)
	}
	_, err = h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	var refused *SelectionError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), `notify.datadog.secret "dd_key" is not defined (Admin, Secrets)`) {
		t.Fatalf("Create = %v, want a refusal naming the secret", err)
	}
	if _, err := store.CreateSecret(ctx, h.pool, store.Secret{Name: "dd_key", Label: "datadog", ARN: "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/dd-AbCdEf"}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false); err != nil {
		t.Fatalf("after defining the secret: Create = %v", err)
	}
}
