//go:build integration

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func countRows(t *testing.T, db DBTX, query string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func TestDeleteJobSourceRemovesTheJobWithItsRunsAndSchedules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	ended := fx.insert(t, pool, "succeeded")
	fx.insert(t, pool, "failed")
	if _, err := CreateSchedule(ctx, pool, newSchedule(fx, "Nightly", time.Now().Add(time.Hour))); err != nil {
		t.Fatalf("CreateSchedule: %v", err)
	}

	// Another job, with a run that names a run of the deleted job as its parent: it must survive.
	other, err := CreateJobSource(ctx, pool, JobSource{FolderID: fx.folderID, Repo: "acme/jobs", Branch: "main", Path: "other.yaml"})
	if err != nil {
		t.Fatalf("CreateJobSource: %v", err)
	}
	foreign := fx.run("succeeded")
	foreign.JobSourceID, foreign.ParentRunID = other.ID, &ended.ID
	kept, err := InsertRun(ctx, pool, foreign, nil, nil)
	if err != nil {
		t.Fatalf("InsertRun for the other job: %v", err)
	}

	removed, err := DeleteJobSource(ctx, pool, fx.sourceID)
	if err != nil {
		t.Fatalf("DeleteJobSource: %v", err)
	}
	if removed.Runs != 2 || len(removed.Schedules) != 1 || removed.Schedules[0] != "Nightly" {
		t.Errorf("removed = %+v, want 2 runs and the schedule Nightly", removed)
	}
	if _, err := GetJobSource(ctx, pool, fx.sourceID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetJobSource after delete = %v, want ErrNotFound", err)
	}
	if n := countRows(t, pool, "SELECT count(*) FROM runs WHERE job_source_id = $1", fx.sourceID); n != 0 {
		t.Errorf("%d runs of the deleted job are left", n)
	}
	if n := countRows(t, pool, "SELECT count(*) FROM schedules WHERE job_source_id = $1", fx.sourceID); n != 0 {
		t.Errorf("%d schedules of the deleted job are left", n)
	}
	if n := countRows(t, pool, "SELECT count(*) FROM runs WHERE id = $1 AND parent_run_id IS NULL", kept.ID); n != 1 {
		t.Errorf("the other job's run was removed or still names a deleted parent")
	}
	if _, err := DeleteJobSource(ctx, pool, fx.sourceID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting it again = %v, want ErrNotFound", err)
	}
}

func TestDeleteJobSourceIsRefusedWhileARunHasNotEnded(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	fx.insert(t, pool, "succeeded")
	fx.insert(t, pool, "running")

	if _, err := DeleteJobSource(ctx, pool, fx.sourceID); !errors.Is(err, ErrJobBusy) {
		t.Fatalf("DeleteJobSource with a running run = %v, want ErrJobBusy", err)
	}
	if n := countRows(t, pool, "SELECT count(*) FROM runs WHERE job_source_id = $1", fx.sourceID); n != 2 {
		t.Errorf("a refused delete removed runs: %d left, want 2", n)
	}
	if _, err := GetJobSource(ctx, pool, fx.sourceID); err != nil {
		t.Errorf("a refused delete removed the job: %v", err)
	}
}

func TestUpdateJobSourceLocationMovesTheRecordAndRenamesItsRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "succeeded")

	if err := UpdateJobSourceLocation(ctx, pool, fx.sourceID, "acme/deploy", "dev", "jobs/api.yaml", "deploy-api-v2"); err != nil {
		t.Fatalf("UpdateJobSourceLocation: %v", err)
	}
	got, err := GetJobSource(ctx, pool, fx.sourceID)
	if err != nil {
		t.Fatalf("GetJobSource: %v", err)
	}
	if got.Repo != "acme/deploy" || got.Branch != "dev" || got.Path != "jobs/api.yaml" || got.JobID != "deploy-api-v2" {
		t.Errorf("after update = %s %s %s %s", got.Repo, got.Branch, got.Path, got.JobID)
	}
	var runJobID string
	if err := pool.QueryRow(ctx, "SELECT job_id FROM runs WHERE id = $1", run.ID).Scan(&runJobID); err != nil || runJobID != "deploy-api-v2" {
		t.Errorf("the run's job id = %q, %v, want it to follow the rename", runJobID, err)
	}

	// Another source may not take a place or an id that is in use.
	other, err := CreateJobSource(ctx, pool, JobSource{FolderID: fx.folderID, Repo: "acme/jobs", Branch: "main", Path: "other.yaml", JobID: "other"})
	if err != nil {
		t.Fatalf("CreateJobSource: %v", err)
	}
	if err := UpdateJobSourceLocation(ctx, pool, other.ID, "acme/deploy", "dev", "jobs/api.yaml", "other"); !errors.Is(err, ErrDuplicate) {
		t.Errorf("taking a used place = %v, want ErrDuplicate", err)
	}
	if err := UpdateJobSourceLocation(ctx, pool, other.ID, "acme/jobs", "main", "moved.yaml", "deploy-api-v2"); !errors.Is(err, ErrDuplicate) {
		t.Errorf("taking a used job id = %v, want ErrDuplicate", err)
	}
	if err := UpdateJobSourceLocation(ctx, pool, 999999, "a/b", "main", "x.yaml", "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown source = %v, want ErrNotFound", err)
	}
}
