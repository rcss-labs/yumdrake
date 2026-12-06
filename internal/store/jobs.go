package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"
)

// JobSource is one YAML job file tracked in a repository.
type JobSource struct {
	ID                  int64
	FolderID            int64
	Repo, Branch, Path  string // Repo is "owner/name"
	JobID, Title        string // empty until first good read
	LastGood            []byte // JSON of spec.Job, nil until first good read
	LastGoodCommit      string
	LastGoodSource      string // raw YAML text of the last good commit, "" when not stored
	Runnable            bool
	Problems            []byte // JSON of spec.Problems for the newest commit, nil when clean
	ProblemsCommit      string
	CheckedAt, SyncedAt *time.Time
	// SyncError is the last failure to reach GitHub for this source (empty
	// when the last contact succeeded) and SyncErrorAt when it happened.
	SyncError   string
	SyncErrorAt *time.Time
	// PendingFolder is the folder path the job file names when it differs from
	// the folder the job is pinned in (FolderID); "" when nothing is pending.
	PendingFolder string
}

const jobSourceColumns = `id, COALESCE(folder_id, 0), repo, branch, path, job_id, title, last_good, last_good_commit, last_good_source,
	runnable, problems, problems_commit, checked_at, synced_at,
	COALESCE(sync_error, ''), sync_error_at, pending_folder`

func scanJobSource(row interface{ Scan(...any) error }) (JobSource, error) {
	var s JobSource
	err := row.Scan(&s.ID, &s.FolderID, &s.Repo, &s.Branch, &s.Path, &s.JobID, &s.Title, &s.LastGood,
		&s.LastGoodCommit, &s.LastGoodSource, &s.Runnable, &s.Problems, &s.ProblemsCommit, &s.CheckedAt, &s.SyncedAt,
		&s.SyncError, &s.SyncErrorAt, &s.PendingFolder)
	return s, err
}

// CreateJobSource registers a source. A zero FolderID leaves it without a
// folder until its first good sync reads one from the job file. JobID is the
// id the file declares, kept from the start so a job whose file has other
// problems still has an address. It returns ErrDuplicate when (repo, branch,
// path) is already tracked or JobID belongs to another source.
func CreateJobSource(ctx context.Context, db DBTX, s JobSource) (JobSource, error) {
	var folder *int64
	if s.FolderID != 0 {
		folder = &s.FolderID
	}
	row := db.QueryRow(ctx,
		`INSERT INTO job_sources (folder_id, repo, branch, path, job_id) VALUES ($1, $2, $3, $4, $5)
		 RETURNING `+jobSourceColumns, folder, s.Repo, s.Branch, s.Path, s.JobID)
	created, err := scanJobSource(row)
	if err != nil {
		return JobSource{}, fmt.Errorf("create job source: %w", mapError(err))
	}
	return created, nil
}

// ListJobSources returns all sources ordered by id.
func ListJobSources(ctx context.Context, db DBTX) ([]JobSource, error) {
	rows, err := db.Query(ctx, "SELECT "+jobSourceColumns+" FROM job_sources ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("list job sources: %w", err)
	}
	defer rows.Close()
	var out []JobSource
	for rows.Next() {
		s, err := scanJobSource(rows)
		if err != nil {
			return nil, fmt.Errorf("scan job source: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// GetJobSource returns ErrNotFound when id does not exist.
func GetJobSource(ctx context.Context, db DBTX, id int64) (JobSource, error) {
	s, err := scanJobSource(db.QueryRow(ctx, "SELECT "+jobSourceColumns+" FROM job_sources WHERE id = $1", id))
	if err != nil {
		return JobSource{}, fmt.Errorf("get job source: %w", mapError(err))
	}
	return s, nil
}

// GetJobSourceByJobID returns the source whose job file declares jobID (the
// `job:` line), or ErrNotFound. An empty jobID never matches: sources that
// were never read have no id.
func GetJobSourceByJobID(ctx context.Context, db DBTX, jobID string) (JobSource, error) {
	if jobID == "" {
		return JobSource{}, fmt.Errorf("get job source by job id: %w", ErrNotFound)
	}
	s, err := scanJobSource(db.QueryRow(ctx, "SELECT "+jobSourceColumns+" FROM job_sources WHERE job_id = $1", jobID))
	if err != nil {
		return JobSource{}, fmt.Errorf("get job source by job id: %w", mapError(err))
	}
	return s, nil
}

// MoveJobSource changes the folder. It returns ErrNotFound when the source does
// not exist.
func MoveJobSource(ctx context.Context, db DBTX, id, folderID int64) error {
	tag, err := db.Exec(ctx, "UPDATE job_sources SET folder_id = $2 WHERE id = $1", id, folderID)
	if err != nil {
		return fmt.Errorf("move job source: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("move job source: %w", ErrNotFound)
	}
	return nil
}

// SetJobPendingFolder records the folder path the job file names while the job
// stays in its pinned folder; "" clears it. ErrNotFound when the source does not
// exist.
func SetJobPendingFolder(ctx context.Context, db DBTX, id int64, folder string) error {
	tag, err := db.Exec(ctx, "UPDATE job_sources SET pending_folder = $2 WHERE id = $1", id, folder)
	if err != nil {
		return fmt.Errorf("set job pending folder: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set job pending folder: %w", ErrNotFound)
	}
	return nil
}

// SaveJobGood stores the last good definition with the YAML text it was parsed
// from (same write, so they always match) and sets synced_at and
// checked_at to at. It does not touch runnable or problems: a valid read calls
// SaveJobProblems(..., nil, commit, true, at) in the same transaction. It
// returns ErrDuplicate when jobID belongs to another source and ErrNotFound
// when the source does not exist.
func SaveJobGood(ctx context.Context, db DBTX, id int64, job []byte, source, jobID, title, commit string, at time.Time) error {
	tag, err := db.Exec(ctx,
		`UPDATE job_sources SET last_good = $2, job_id = $3, title = $4, last_good_commit = $5,
		        last_good_source = $7, synced_at = $6, checked_at = $6
		 WHERE id = $1`, id, job, jobID, title, commit, dbTime(at), source)
	if err != nil {
		return fmt.Errorf("save job good: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("save job good: %w", ErrNotFound)
	}
	return nil
}

// FillJobSource stores the text of the last good commit for a row written
// before the text was kept. It changes nothing unless commit is still the
// last good commit and no text is stored, so text and parsed form always come
// from the same commit.
func FillJobSource(ctx context.Context, db DBTX, id int64, commit, source string) error {
	_, err := db.Exec(ctx,
		"UPDATE job_sources SET last_good_source = $3 WHERE id = $1 AND last_good_commit = $2 AND last_good_source = ''",
		id, commit, source)
	if err != nil {
		return fmt.Errorf("fill job source: %w", err)
	}
	return nil
}

// SaveJobProblems sets problems (nil stores SQL NULL), problems_commit,
// runnable and checked_at.
func SaveJobProblems(ctx context.Context, db DBTX, id int64, problems []byte, commit string, runnable bool, at time.Time) error {
	tag, err := db.Exec(ctx,
		`UPDATE job_sources SET problems = $2, problems_commit = $3, runnable = $4, checked_at = $5
		 WHERE id = $1`, id, problems, commit, runnable, dbTime(at))
	if err != nil {
		return fmt.Errorf("save job problems: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("save job problems: %w", ErrNotFound)
	}
	return nil
}

// TouchJobChecked records a successful poll that found nothing new.
func TouchJobChecked(ctx context.Context, db DBTX, id int64, at time.Time) error {
	tag, err := db.Exec(ctx, "UPDATE job_sources SET checked_at = $2 WHERE id = $1", id, dbTime(at))
	if err != nil {
		return fmt.Errorf("touch job checked: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("touch job checked: %w", ErrNotFound)
	}
	return nil
}

// SetJobRunnable changes only the runnable flag; checked_at, problems and the
// stored definition stay as they are.
func SetJobRunnable(ctx context.Context, db DBTX, id int64, runnable bool) error {
	tag, err := db.Exec(ctx, "UPDATE job_sources SET runnable = $2 WHERE id = $1", id, runnable)
	if err != nil {
		return fmt.Errorf("set job runnable: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set job runnable: %w", ErrNotFound)
	}
	return nil
}

// SetJobSyncError records a failure to reach GitHub; definitions are untouched.
func SetJobSyncError(ctx context.Context, db DBTX, id int64, message string, at time.Time) error {
	tag, err := db.Exec(ctx, "UPDATE job_sources SET sync_error = $2, sync_error_at = $3 WHERE id = $1", id, message, dbTime(at))
	if err != nil {
		return fmt.Errorf("set job sync error: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("set job sync error: %w", ErrNotFound)
	}
	return nil
}

// ClearJobSyncError removes the recorded failure; a source without one is not an error.
func ClearJobSyncError(ctx context.Context, db DBTX, id int64) error {
	_, err := db.Exec(ctx,
		"UPDATE job_sources SET sync_error = NULL, sync_error_at = NULL WHERE id = $1 AND sync_error IS NOT NULL", id)
	if err != nil {
		return fmt.Errorf("clear job sync error: %w", err)
	}
	return nil
}

// ErrJobBusy means the job has a run that has not ended, so it cannot be deleted.
var ErrJobBusy = errors.New("the job has a run that has not ended")

// JobDeletion says what went with a deleted job.
type JobDeletion struct {
	// Runs is how many runs were removed, with their steps, legs, logs, approvals and notifications.
	Runs int
	// Schedules and Triggers are the names of the job's schedules and triggers, which were removed too.
	Schedules, Triggers []string
	// LogArchiveKeys are the objects that hold archived logs of the removed runs; the caller removes them.
	LogArchiveKeys []string
}

// DeleteJobSource removes a job with everything of it: its schedules, its
// triggers and every run with its history. Pass a transaction, so a failure
// leaves the job whole. It returns ErrNotFound for an unknown id and ErrJobBusy
// while a run of the job has not ended. A run of another job that names one of
// the removed runs as its parent stays and loses the link.
func DeleteJobSource(ctx context.Context, db DBTX, id int64) (JobDeletion, error) {
	fail := func(err error) (JobDeletion, error) {
		return JobDeletion{}, fmt.Errorf("delete job source: %w", mapError(err))
	}
	// The row lock keeps a new run, schedule or trigger of this job out until the delete is decided.
	var locked int64
	if err := db.QueryRow(ctx, "SELECT id FROM job_sources WHERE id = $1 FOR UPDATE", id).Scan(&locked); err != nil {
		return fail(err)
	}
	var busy bool
	if err := db.QueryRow(ctx,
		"SELECT EXISTS (SELECT 1 FROM runs WHERE job_source_id = $1 AND state NOT IN "+FinalRunStatesSQL+")", id).Scan(&busy); err != nil {
		return fail(err)
	}
	if busy {
		return fail(ErrJobBusy)
	}
	var removed JobDeletion
	var err error
	if removed.Schedules, err = textColumn(ctx, db, "DELETE FROM schedules WHERE job_source_id = $1 RETURNING name", id); err != nil {
		return fail(err)
	}
	if removed.Triggers, err = textColumn(ctx, db, "DELETE FROM triggers WHERE job_source_id = $1 RETURNING name", id); err != nil {
		return fail(err)
	}
	if removed.LogArchiveKeys, err = textColumn(ctx, db,
		"SELECT z.key FROM log_archives z JOIN runs r ON r.id = z.run_id WHERE r.job_source_id = $1", id); err != nil {
		return fail(err)
	}
	if _, err := db.Exec(ctx, `UPDATE runs SET parent_run_id = NULL
		WHERE job_source_id <> $1 AND parent_run_id IN (SELECT id FROM runs WHERE job_source_id = $1)`, id); err != nil {
		return fail(err)
	}
	tag, err := db.Exec(ctx, "DELETE FROM runs WHERE job_source_id = $1", id)
	if err != nil {
		return fail(err)
	}
	removed.Runs = int(tag.RowsAffected())
	if _, err := db.Exec(ctx, "DELETE FROM job_sources WHERE id = $1", id); err != nil {
		return fail(err)
	}
	sort.Strings(removed.Schedules)
	sort.Strings(removed.Triggers)
	return removed, nil
}

// textColumn runs a query that returns one text column and collects it.
func textColumn(ctx context.Context, db DBTX, query string, args ...any) ([]string, error) {
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := []string{}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

// UpdateJobSourceLocation points a job at another file: its repository, branch
// and path, and the job id that file declares. The job's runs take the new job
// id, so they stay with the job when the id changes. Pass a transaction. It
// returns ErrNotFound for an unknown id and ErrDuplicate when the place or the
// job id belongs to another source.
func UpdateJobSourceLocation(ctx context.Context, db DBTX, id int64, repo, branch, path, jobID string) error {
	tag, err := db.Exec(ctx, "UPDATE job_sources SET repo = $2, branch = $3, path = $4, job_id = $5 WHERE id = $1",
		id, repo, branch, path, jobID)
	if err != nil {
		return fmt.Errorf("update job source location: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("update job source location: %w", ErrNotFound)
	}
	if _, err := db.Exec(ctx, "UPDATE runs SET job_id = $2 WHERE job_source_id = $1 AND job_id <> $2", id, jobID); err != nil {
		return fmt.Errorf("update job source location: rename runs: %w", mapError(err))
	}
	return nil
}
