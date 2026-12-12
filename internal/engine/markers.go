package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// enqueueMarkers queues the deploy markers of a run that has finished: one set
// of rows for each service the run updated (the services the finished message
// counts as updated) that also had a version deployed by an ordinary step; a
// job that only restarts or verifies marks nothing. A restore marks every
// service it updated. The rows go to the outbox in the transaction that ends
// the run; the outbox keeps one row per run and kind, so asking again for the
// final message adds nothing. Like message content, what cannot be read (the
// manifest, the inventory) leaves the markers out and never fails the
// transition; only database errors are returned.
func (e *Engine) enqueueMarkers(ctx context.Context, tx pgx.Tx, run store.Run, job spec.Job, now time.Time) error {
	switch run.State {
	case "succeeded", "partially_succeeded", "failed":
	default:
		return nil
	}
	event := notify.Event{Run: run}
	if err := e.describeOutcome(ctx, tx, &event); err != nil {
		return err
	}
	updated := event.UpdatedServices
	if run.Kind != "restore" {
		var err error
		if updated, err = servicesThatDeployed(ctx, tx, run.ID, updated); err != nil {
			return err
		}
	}
	if len(updated) == 0 {
		return nil
	}
	var planned manifest.Manifest
	if len(run.Manifest) == 0 || json.Unmarshal(run.Manifest, &planned) != nil {
		return nil
	}
	versions := map[string]string{}
	for _, s := range planned.Services {
		versions[s.Name] = s.Version
	}
	var inventory spec.Inventory
	snapshot, err := store.SnapshotByID(ctx, tx, run.InventorySnapshotID)
	if err != nil {
		return err
	}
	if json.Unmarshal(snapshot.Inventory, &inventory) != nil {
		return nil
	}
	at := now
	if run.FinishedAt != nil {
		at = *run.FinishedAt
	}
	runURL := strings.TrimRight(e.publicURL, "/") + fmt.Sprintf("/runs/%d", run.ID)
	for _, service := range updated {
		marker := notify.Marker{
			Restore: run.Kind == "restore", Service: service, Environment: run.Environment, Version: versions[service],
			JobID: run.JobID, RunID: run.ID, RunURL: runURL, At: at,
		}
		var rows []notify.MarkerRow
		if e.markerMetric {
			rows = append(rows, notify.MarkerRow{Target: notify.MarkerTargetMetric, Marker: marker})
		}
		for _, dashboard := range inventory.Services[service].Environments[run.Environment].CloudWatchDashboards {
			rows = append(rows, notify.MarkerRow{Target: notify.MarkerTargetDashboard, Marker: marker, Account: run.AWSAccount, Dashboard: dashboard})
		}
		if job.Coralogix != nil {
			coralogix := *job.Coralogix
			rows = append(rows, notify.MarkerRow{Target: notify.MarkerTargetCoralogix, Marker: marker, Coralogix: &coralogix})
		}
		if job.Grafana != nil {
			grafana := *job.Grafana
			rows = append(rows, notify.MarkerRow{Target: notify.MarkerTargetGrafana, Marker: marker, Grafana: &grafana})
		}
		if job.Datadog != nil {
			datadog := *job.Datadog
			rows = append(rows, notify.MarkerRow{Target: notify.MarkerTargetDatadog, Marker: marker, Datadog: &datadog})
		}
		for _, row := range rows {
			if err := notify.EnqueueMarker(ctx, tx, row, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// servicesThatDeployed keeps the services that have a succeeded leg of an
// ordinary step (not one of the blocks after the run) whose action deploys a
// version.
func servicesThatDeployed(ctx context.Context, tx pgx.Tx, runID int64, services []string) ([]string, error) {
	steps, err := store.StepsOfRun(ctx, tx, runID)
	if err != nil {
		return nil, err
	}
	legs, err := store.LegsOfRun(ctx, tx, runID)
	if err != nil {
		return nil, err
	}
	afterwards := afterStepPhases(steps)
	deploys := map[int64]bool{}
	for _, s := range steps {
		if _, after := afterwards[s.ID]; !after && slices.Contains(spec.OnFailureForbiddenActions, s.Use) {
			deploys[s.ID] = true
		}
	}
	deployed := map[string]bool{}
	for _, l := range legs {
		if l.Kind == "step" && l.StepID != nil && deploys[*l.StepID] && l.State == legSucceeded {
			deployed[l.Service] = true
		}
	}
	var kept []string
	for _, service := range services {
		if deployed[service] {
			kept = append(kept, service)
		}
	}
	return kept, nil
}
