package engine

import (
	"context"
	"encoding/json"
	"fmt"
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
// counts as updated). The rows go to the outbox in the transaction that ends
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
	if len(event.UpdatedServices) == 0 {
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
	for _, service := range event.UpdatedServices {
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
		for _, row := range rows {
			if err := notify.EnqueueMarker(ctx, tx, row, now); err != nil {
				return err
			}
		}
	}
	return nil
}
