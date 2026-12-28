// Package sync polls GitHub and keeps the stored inventory and job definitions
// current. The inventory is activated one commit at a time as a whole, and each
// job keeps its last good version when a newer commit is invalid.
//
// Two kinds of failure are kept apart on purpose. A source error (network,
// 5xx, rate limit, missing connection, unreadable branch) says nothing about
// the YAML, so it changes no stored row and is returned. A definitions error
// (a file that does not parse or validate) is a result: it is stored as
// problems next to the commit that caused it.
package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	gosync "sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Source reads a repository. It is satisfied by *github.Client.
type Source interface {
	HeadCommit(ctx context.Context, repo, branch string) (string, error)
	ListFiles(ctx context.Context, repo, commit, dir string) ([]string, error)
	ReadFile(ctx context.Context, repo, commit, path string) ([]byte, error)
	// BranchProtected reports whether the branch has branch protection.
	BranchProtected(ctx context.Context, repo, branch string) (bool, error)
}

// SourceFor looks up (and decrypts) the connection for a repository owner.
type SourceFor func(ctx context.Context, owner string) (Source, error)

// Engine syncs the inventory and the job sources.
type Engine struct {
	pool    *pgxpool.Pool
	sources SourceFor
	log     *slog.Logger
	now     func() time.Time
	// local serialises callers inside this process (a 1-slot semaphore) before
	// any of them takes a pool connection, so at most one connection per
	// process waits on or holds the advisory lock; see withLock.
	local chan struct{}
	// backfilled holds the rows whose missing file text was already attempted
	// in this process. A row that cannot be filled (old commit gone, files
	// changed) would otherwise be read from GitHub again on every poll.
	backfillMu gosync.Mutex
	backfilled map[string]bool
}

// firstBackfill reports true once per key for the life of the engine. It also
// marks a rejected inventory commit as re-checked by this process.
func (e *Engine) firstBackfill(key string) bool {
	e.backfillMu.Lock()
	defer e.backfillMu.Unlock()
	if e.backfilled[key] {
		return false
	}
	e.backfilled[key] = true
	return true
}

// NewEngine builds an engine. now supplies every stored timestamp.
func NewEngine(pool *pgxpool.Pool, sources SourceFor, log *slog.Logger, now func() time.Time) *Engine {
	return &Engine{pool: pool, sources: sources, log: log, now: now, local: make(chan struct{}, 1), backfilled: map[string]bool{}}
}

const noInventoryMessage = "no active inventory yet"

// SyncJob brings one job source up to date with the head of its branch. It
// serialises with every other sync (see withLock). It never moves a job to
// another folder; see SyncJobAcceptingMove.
func (e *Engine) SyncJob(ctx context.Context, jobSourceID int64) error {
	return e.withLock(ctx, func(ctx context.Context) error {
		return e.syncJobAndAlign(ctx, jobSourceID, nil, &FolderMove{})
	})
}

// MoveAcceptance is a person's request, made through a manual sync, to accept
// the move of a job to the folder its file names. The move happens only when
// MayMove says so; Actor is recorded as the author of the move.
type MoveAcceptance struct {
	Actor auth.Principal
	// MayMove reports whether the person may manage jobs in both folders. from
	// is the folder the job is pinned in; to is the folder its file names, or,
	// when that does not exist yet, the deepest existing folder above it (0 when
	// even the top level is new, which only an unscoped grant covers).
	MayMove func(fromFolderID, toFolderID int64) bool
}

// FolderMove says what a sync did about a folder the file names that differs
// from the job's pinned folder.
type FolderMove struct {
	// Moved is true when this sync moved the job.
	Moved bool
	// Pending is the folder the file names while the job stays where it is; ""
	// when nothing is pending.
	Pending string
	// Reason, set with Pending on an acceptance that was refused, says why.
	Reason string
}

// SyncJobAcceptingMove is SyncJob for a person who presses Sync: when the file
// names another folder than the one the job is pinned in, the job moves if
// accept.MayMove allows it. Otherwise it behaves like SyncJob and the result
// says the move is still pending and why.
func (e *Engine) SyncJobAcceptingMove(ctx context.Context, jobSourceID int64, accept MoveAcceptance) (FolderMove, error) {
	var outcome FolderMove
	err := e.withLock(ctx, func(ctx context.Context) error {
		return e.syncJobAndAlign(ctx, jobSourceID, &accept, &outcome)
	})
	return outcome, err
}

// syncJobAndAlign is syncJob followed by the alignment of folder names, which
// a file read here (or an accepted move) may have changed.
func (e *Engine) syncJobAndAlign(ctx context.Context, jobSourceID int64, accept *MoveAcceptance, outcome *FolderMove) error {
	if err := e.syncJob(ctx, jobSourceID, accept, outcome); err != nil {
		return err
	}
	if err := e.alignFolderNames(ctx); err != nil {
		return fmt.Errorf("align folder names: %w", err)
	}
	return nil
}

// syncJob is SyncJob without the lock; the caller must hold it. outcome is
// filled in when the job's file was read and stored.
func (e *Engine) syncJob(ctx context.Context, jobSourceID int64, accept *MoveAcceptance, outcome *FolderMove) error {
	job, err := store.GetJobSource(ctx, e.pool, jobSourceID)
	if err != nil {
		return err
	}

	snapshot, haveInventory, err := store.ActiveSnapshot(ctx, e.pool)
	if err != nil {
		return err
	}
	if !haveInventory {
		// The problem is stored without a commit so that every round reads the
		// file again until an inventory exists.
		problems := spec.Problems{{File: job.Path, Message: noInventoryMessage}}
		return e.saveJobProblems(ctx, e.pool, job, problems, "", false, e.now())
	}
	var inventory spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
		return fmt.Errorf("decode active inventory: %w", err)
	}

	// A source error stores only the failure message; definitions stay as they
	// are. It is cleared once GitHub has answered again.
	fail := func(what string, err error, attrs ...any) error {
		e.recordSyncError(ctx, what, err, func(message string, at time.Time) error {
			return store.SetJobSyncError(ctx, e.pool, job.ID, message, at)
		})
		e.recordGitHubCheck(ctx, job.Repo, err)
		return e.sourceError(what, err, append(attrs, "job_source_id", job.ID, "repo", job.Repo)...)
	}
	// SourceFor errors are stored and shown to users as they are: the
	// implementation must return credential-free errors.
	source, err := e.sourceForRepo(ctx, job.Repo)
	if err != nil {
		return fail("job source", err)
	}
	head, err := source.HeadCommit(ctx, job.Repo, job.Branch)
	if err != nil {
		return fail("read job branch head", err, "branch", job.Branch)
	}
	e.recordGitHubCheck(ctx, job.Repo, nil)
	if err := store.ClearJobSyncError(ctx, e.pool, job.ID); err != nil {
		return err
	}

	// A row written before the text was kept gets it from the last good commit
	// (never from the head, which may be a rejected one).
	if job.LastGood != nil && job.LastGoodSource == "" && job.LastGoodCommit != "" &&
		e.firstBackfill(fmt.Sprintf("job:%d:%s", job.ID, job.LastGoodCommit)) {
		// Best effort: a failure is logged and the sync goes on.
		text, err := source.ReadFile(ctx, job.Repo, job.LastGoodCommit, job.Path)
		if err == nil {
			err = store.FillJobSource(ctx, e.pool, job.ID, job.LastGoodCommit, string(text))
		}
		if err != nil {
			e.log.Warn("skipped filling job file text", "job_source_id", job.ID, "commit", job.LastGoodCommit, "error", err.Error())
		}
	}

	// Unchanged means: nothing new at the head and the file was last checked
	// against the inventory that is active now. A job re-validated at
	// activation, or read since, has checked_at at or after ActivatedAt.
	// A person accepting a pending folder move reads the file again, so the
	// move is decided on the file as it is now.
	acceptingPending := accept != nil && job.PendingFolder != ""
	// A job refused because of another job (the job it starts is not registered
	// yet, a cycle, versions or inputs that do not fit) is read again every round:
	// the other job may change without this file changing.
	waitingForJob := bytes.Contains(job.Problems, []byte(`"other_job"`))
	if head == newestSeenCommit(job) && job.CheckedAt != nil && !job.CheckedAt.Before(snapshot.ActivatedAt) && !acceptingPending && !waitingForJob {
		return store.TouchJobChecked(ctx, e.pool, job.ID, e.now())
	}

	data, err := source.ReadFile(ctx, job.Repo, head, job.Path)
	if err != nil {
		return fail("read job file", err, "commit", head)
	}
	at := e.now() // taken after the reads, just before the write
	includes := &includeReader{ctx: ctx, source: source, repo: job.Repo, commit: head}
	parsed, problems := spec.ParseJobWith(job.Path, data, includes.resolve)
	if includes.err != nil {
		// Unlike a steps file that is missing, a failed read says nothing about
		// the YAML: nothing is stored and the head is read again next round.
		return fail("read included steps file", includes.err, "commit", head)
	}
	if len(problems) == 0 {
		problems = spec.ValidateJob(parsed, inventory)
	}
	if len(problems) == 0 && (len(parsed.RunJobSteps()) > 0 || len(parsed.Requires) > 0) {
		// The run-job steps and requires entries are checked against the other
		// jobs as they are now.
		others, err := lastGoodJobsExcept(ctx, e.pool, job.ID)
		if err != nil {
			return err
		}
		others[parsed.ID] = parsed
		if len(parsed.RunJobSteps()) > 0 {
			problems = spec.CheckRunJobs(parsed, others)
		}
		problems = append(problems, spec.CheckRequires(parsed, others, inventory)...)
	}
	if len(problems) > 0 {
		// Keep LastGood; the job stays runnable only if it already was.
		return e.saveJobProblems(ctx, e.pool, job, problems, head, job.Runnable && job.LastGood != nil, at)
	}

	definition, err := json.Marshal(parsed)
	if err != nil {
		return fmt.Errorf("encode job %q: %w", parsed.ID, err)
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin job save: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	err = store.SaveJobGood(ctx, tx, job.ID, definition, string(data), parsed.ID, parsed.Title, head, at)
	if err == nil && job.JobID != "" && job.JobID != parsed.ID {
		err = e.recordIDChange(ctx, tx, job, parsed.ID, at)
	}
	if err == nil {
		err = reconcileTriggers(ctx, tx, job.ID, parsed, at)
	}
	if err == nil {
		// Warnings are stored beside a good read: the job is runnable and the
		// commit is the last good one.
		err = e.saveJobWarnings(ctx, tx, job, spec.RequiresTriggerWarnings(parsed, inventory), head, at)
	}
	if err == nil {
		*outcome, err = placeJob(ctx, tx, job, parsed.Folder, accept, at)
	}
	if errors.Is(err, store.ErrDuplicate) {
		_ = tx.Rollback(ctx)
		duplicate := spec.Problems{{File: job.Path, Line: 0, Message: fmt.Sprintf("job id %q is already used by another job source", parsed.ID)}}
		return e.saveJobProblems(ctx, e.pool, job, duplicate, head, job.Runnable && job.LastGood != nil, at)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit job save: %w", err)
	}
	return nil
}

// recordIDChange handles a job whose file now declares another `job:` id. A
// freeze scoped to named jobs stores the id text, so the active freezes that
// name the old id are rewritten to the new one in the same transaction;
// otherwise renaming the job in its file would lift the freeze. The change is
// audited as job.id_change, by the system.
func (e *Engine) recordIDChange(ctx context.Context, tx store.DBTX, job store.JobSource, newID string, at time.Time) error {
	frozen, err := store.RenameJobInFreezes(ctx, tx, job.JobID, newID, at)
	if err != nil {
		return err
	}
	detail := map[string]any{"from": job.JobID, "to": newID, "path": job.Path}
	if len(frozen) > 0 {
		detail["freezes"] = frozen
	}
	return audit.Record(ctx, tx, nil, at, audit.Event{Action: "job.id_change", TargetType: "job_source",
		TargetID: strconv.FormatInt(job.ID, 10), Detail: detail})
}

// placeJob decides the folder of a job whose file names folder. A job's folder
// is pinned: it is set when the job is registered and the sync never changes
// it, because every folder-scoped permission is checked against it and the file
// is written by people who may not hold those permissions. When the file names
// another folder the job stays and the folder is kept as the pending move; it is
// moved only when accept says the person pressing Sync may manage jobs in both
// folders. A job without any folder (registered while its file named no usable
// folder, or a row from before folders were pinned) is treated the same way,
// with "any folder" as the starting point: the sync only records the file's
// folder as pending, and a person who may manage jobs without a folder limit
// and in the named folder accepts it.
// Every folder it creates is audited as folder.create and a move as
// job.folder_change, in the transaction that stores the good version; the actor
// is the accepting person.
func placeJob(ctx context.Context, tx store.DBTX, job store.JobSource, folder string, accept *MoveAcceptance, at time.Time) (FolderMove, error) {
	names := strings.Split(folder, "/")
	folders, err := store.ListFolders(ctx, tx)
	if err != nil {
		return FolderMove{}, err
	}
	namedID, nearestID := store.LocateFolderPath(folders, names)
	fromPath := ""
	for _, f := range folders {
		if f.ID == job.FolderID {
			fromPath = strings.Join(f.Path, "/")
		}
	}

	var actor *auth.Principal
	switch {
	case job.FolderID != 0 && namedID == job.FolderID:
		return FolderMove{}, store.SetJobPendingFolder(ctx, tx, job.ID, "")
	case accept == nil:
		return FolderMove{Pending: folder}, store.SetJobPendingFolder(ctx, tx, job.ID, folder)
	default:
		toID := namedID
		if toID == 0 {
			toID = nearestID
		}
		if accept.MayMove == nil || !accept.MayMove(job.FolderID, toID) {
			reason := fmt.Sprintf("the file names folder %s; the job stays in %s because you may not manage jobs in both folders", folder, fromPath)
			if job.FolderID == 0 {
				reason = fmt.Sprintf("the file names folder %s; the job has no folder because you may not manage jobs in every folder and in %s", folder, folder)
			}
			return FolderMove{Pending: folder, Reason: reason}, store.SetJobPendingFolder(ctx, tx, job.ID, folder)
		}
		actor = &accept.Actor
	}

	folderID, created, err := store.EnsureFolderPath(ctx, tx, names)
	if err != nil {
		// Cut the chain: a folder rule must not look like a duplicate job id.
		return FolderMove{}, fmt.Errorf("place job in folder %q: %v", folder, err) //nolint:errorlint // see above
	}
	for _, f := range created {
		detail := map[string]any{"name": f.Name, "path": strings.Join(f.Path, "/")}
		if f.ParentID != 0 {
			detail["parent_id"] = f.ParentID
		}
		err := audit.Record(ctx, tx, actor, at, audit.Event{Action: "folder.create", TargetType: "folder",
			TargetID: strconv.FormatInt(f.ID, 10), Detail: detail})
		if err != nil {
			return FolderMove{}, err
		}
	}
	if err := store.SetJobPendingFolder(ctx, tx, job.ID, ""); err != nil {
		return FolderMove{}, err
	}
	if folderID == job.FolderID {
		return FolderMove{}, nil
	}
	if err := store.MoveJobSource(ctx, tx, job.ID, folderID); err != nil {
		return FolderMove{}, err
	}
	err = audit.Record(ctx, tx, actor, at, audit.Event{Action: "job.folder_change", TargetType: "job_source",
		TargetID: strconv.FormatInt(job.ID, 10), Detail: map[string]any{"from": fromPath, "to": folder, "path": job.Path}})
	return FolderMove{Moved: actor != nil}, err
}

// newestSeenCommit is the newest commit read for the job: the one the stored
// problems belong to, or else the last good one.
func newestSeenCommit(job store.JobSource) string {
	if job.Problems != nil {
		return job.ProblemsCommit
	}
	return job.LastGoodCommit
}

func (e *Engine) saveJobProblems(ctx context.Context, db store.DBTX, job store.JobSource, problems spec.Problems,
	commit string, runnable bool, at time.Time) error {
	encoded, err := json.Marshal(problems.Sorted())
	if err != nil {
		return fmt.Errorf("encode problems: %w", err)
	}
	return store.SaveJobProblems(ctx, db, job.ID, encoded, commit, runnable, at)
}

// saveJobWarnings records a good read of the job: runnable, with warnings, if
// any, stored where problems are (nothing at all when there are none). A
// warning never makes a job unrunnable.
func (e *Engine) saveJobWarnings(ctx context.Context, db store.DBTX, job store.JobSource, warnings spec.Problems, commit string, at time.Time) error {
	if len(warnings) == 0 {
		return store.SaveJobProblems(ctx, db, job.ID, nil, commit, true, at)
	}
	return e.saveJobProblems(ctx, db, job, warnings, commit, true, at)
}

// revalidateJobs checks every job's last good definition against a newly
// activated inventory. It runs inside the activation transaction.
//
// Rule: a job whose newest commit is its last good one (no problems, or
// problems recorded for that same commit) is re-validated: valid means
// runnable with problems cleared, invalid means not runnable with the reasons
// and LastGood kept. A job whose newest commit is a different, rejected one
// keeps those problems untouched, because they describe what its author must
// fix; only its runnable flag follows the last good definition. A job that has
// never had a good read has nothing to validate.
func (e *Engine) revalidateJobs(ctx context.Context, tx store.DBTX, inventory spec.Inventory, at time.Time) error {
	jobs, err := store.ListJobSources(ctx, tx)
	if err != nil {
		return err
	}
	byID, err := lastGoodJobs(jobs, 0)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if job.LastGood == nil {
			continue
		}
		var lastGood spec.Job
		if err := json.Unmarshal(job.LastGood, &lastGood); err != nil {
			return fmt.Errorf("decode last good of job source %d: %w", job.ID, err)
		}
		problems := spec.ValidateJob(lastGood, inventory)
		if len(problems) == 0 && len(lastGood.RunJobSteps()) > 0 {
			// A cycle is a problem of every job in it, so each is checked on its own.
			problems = spec.CheckRunJobs(lastGood, byID)
		}
		if len(problems) == 0 && len(lastGood.Requires) > 0 {
			problems = spec.CheckRequires(lastGood, byID, inventory)
		}
		ownProblems := job.Problems != nil && job.ProblemsCommit != job.LastGoodCommit
		switch {
		case ownProblems:
			err = store.SetJobRunnable(ctx, tx, job.ID, len(problems) == 0)
		case len(problems) == 0:
			err = e.saveJobWarnings(ctx, tx, job, spec.RequiresTriggerWarnings(lastGood, inventory), job.LastGoodCommit, at)
		default:
			err = e.saveJobProblems(ctx, tx, job, problems, job.LastGoodCommit, false, at)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// lastGoodJobs maps the id of every job with a good definition to it, leaving
// out the job source skip (0 leaves none out).
func lastGoodJobs(jobs []store.JobSource, skip int64) (map[string]spec.Job, error) {
	byID := map[string]spec.Job{}
	for _, source := range jobs {
		if source.ID == skip || source.LastGood == nil {
			continue
		}
		var definition spec.Job
		if err := json.Unmarshal(source.LastGood, &definition); err != nil {
			return nil, fmt.Errorf("decode last good of job source %d: %w", source.ID, err)
		}
		byID[definition.ID] = definition
	}
	return byID, nil
}

func lastGoodJobsExcept(ctx context.Context, db store.DBTX, skip int64) (map[string]spec.Job, error) {
	jobs, err := store.ListJobSources(ctx, db)
	if err != nil {
		return nil, err
	}
	return lastGoodJobs(jobs, skip)
}

// ReadJobID reads the job file at the head of the branch, before anything is
// registered, and returns the job id its `job:` line declares and the folder its
// `folder:` line names ("" when the file does not name a valid one). The id is ""
// when the file cannot be read to a valid one (the file or branch is missing,
// the YAML does not parse, `job:` is missing or malformed), and problems then
// say why. When the id is valid, problems are the file's other problems, which
// do not stop a registration. Nothing is stored. A failure to reach GitHub
// matches ErrSource.
func (e *Engine) ReadJobID(ctx context.Context, repo, branch, path string) (id, folder string, problems spec.Problems, err error) {
	source, err := e.sourceForRepo(ctx, repo)
	if err != nil {
		return "", "", nil, e.sourceError("job source", err, "repo", repo)
	}
	notFound := func() (string, string, spec.Problems, error) {
		return "", "", spec.Problems{{File: path, Message: fmt.Sprintf("file %s was not found on branch %s of %s", path, branch, repo)}}, nil
	}
	head, err := source.HeadCommit(ctx, repo, branch)
	if errors.Is(err, github.ErrNotFound) {
		return notFound()
	}
	if err != nil {
		return "", "", nil, e.sourceError("read job branch head", err, "repo", repo, "branch", branch)
	}
	data, err := source.ReadFile(ctx, repo, head, path)
	if errors.Is(err, github.ErrNotFound) {
		return notFound()
	}
	if err != nil {
		return "", "", nil, e.sourceError("read job file", err, "repo", repo, "branch", branch, "commit", head)
	}
	// The caller names the file, and the connection may read files that are not
	// job files at all: only a file that declares itself a job gets its
	// problems reported.
	if !spec.IsJobFile(data) {
		return "", "", spec.Problems{{File: path, Message: "the file is not a Yumdrake job file: it must be a YAML mapping with apiVersion: yumdrake/v1 and kind: Job"}}, nil
	}
	includes := &includeReader{ctx: ctx, source: source, repo: repo, commit: head}
	parsed, problems := spec.ParseJobWith(path, data, includes.resolve)
	if includes.err != nil {
		return "", "", nil, e.sourceError("read included steps file", includes.err, "repo", repo, "branch", branch, "commit", head)
	}
	if !spec.ValidJobID(parsed.ID) {
		if len(problems) == 0 {
			problems = spec.Problems{{File: path, Message: "the file does not declare a valid job id"}}
		}
		return "", "", problems, nil
	}
	return parsed.ID, parsed.Folder, problems, nil
}

// includeReader supplies the steps files a job includes, read at the commit
// the job file was read at. A file that does not exist is the parser's problem
// to report (spec.ErrIncludeNotFound); any other failure is kept in err so the
// caller can treat it as a source error.
type includeReader struct {
	ctx    context.Context
	source Source
	repo   string
	commit string
	err    error
}

func (r *includeReader) resolve(path string) ([]byte, error) {
	data, err := r.source.ReadFile(r.ctx, r.repo, r.commit, path)
	switch {
	case errors.Is(err, github.ErrNotFound):
		return nil, spec.ErrIncludeNotFound
	case errors.Is(err, github.ErrNotRegularFile):
		// A folder, a submodule or a file too large: GitHub works, the path is
		// what is wrong, so it is a problem of the job and not a source error.
		return nil, spec.ErrIncludeNotReadable
	case err != nil:
		if r.err == nil {
			r.err = err
		}
		return nil, err
	}
	return data, nil
}

// BranchProtected asks GitHub whether branch of repo is protected. A failure
// to reach GitHub matches ErrSource.
func (e *Engine) BranchProtected(ctx context.Context, repo, branch string) (bool, error) {
	source, err := e.sourceForRepo(ctx, repo)
	if err != nil {
		return false, e.sourceError("job source", err, "repo", repo)
	}
	protected, err := source.BranchProtected(ctx, repo, branch)
	if err != nil {
		return false, e.sourceError("read branch protection", err, "repo", repo, "branch", branch)
	}
	return protected, nil
}

// sourceForRepo resolves the connection for the owner part of "owner/name".
func (e *Engine) sourceForRepo(ctx context.Context, repo string) (Source, error) {
	owner, _, _ := strings.Cut(repo, "/")
	return e.sources(ctx, owner)
}

// recordSyncError stores a credential-free description of a source error. The
// message is the failing step plus the error text; the GitHub client's errors
// carry only method, path and status, never a token. A cancelled context is not
// a source failure and is not recorded. Failing to record is logged only.
func (e *Engine) recordSyncError(ctx context.Context, what string, err error, save func(message string, at time.Time) error) {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return
	}
	message := truncateMessage("source error: "+what+": "+err.Error(), maxSyncErrorLength)
	if serr := save(message, e.now()); serr != nil {
		e.log.Warn("could not record sync error", "error", serr.Error())
	}
	// A system event counts the failure; failing to record it changes nothing.
	if serr := store.RecordEvent(ctx, e.pool, "sync_failed", e.now()); serr != nil {
		e.log.Warn("could not record sync failure event", "error", serr.Error())
	}
}

// recordGitHubCheck stores when the GitHub connection for repo's owner last
// worked, or its error code. A missing file means GitHub answered, so it counts
// as working. A cancelled context is not recorded. Failing to record is logged
// only and never changes the sync's result.
func (e *Engine) recordGitHubCheck(ctx context.Context, repo string, err error) {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return
	}
	owner, _, _ := strings.Cut(repo, "/")
	at := e.now()
	var rateLimit *github.RateLimitError
	var rerr error
	switch {
	case err == nil || errors.Is(err, github.ErrNotFound):
		rerr = store.RecordConnectionOK(ctx, e.pool, "github", owner, at)
	case errors.As(err, &rateLimit):
		rerr = store.RecordConnectionError(ctx, e.pool, "github", owner, "RateLimited", at)
	default:
		rerr = store.RecordConnectionError(ctx, e.pool, "github", owner, "RequestFailed", at)
	}
	if rerr != nil {
		e.log.Warn("could not record connection check", "kind", "github", "error", rerr.Error())
	}
}

const maxSyncErrorLength = 500

// truncateMessage cuts message to at most max bytes without leaving a partial
// UTF-8 character, which PostgreSQL would reject.
func truncateMessage(message string, max int) string {
	if len(message) <= max {
		return message
	}
	return strings.ToValidUTF8(message[:max], "")
}

// ErrSource marks a failure to reach or read the source (network, GitHub
// status, missing connection). The failure is recorded as sync_error; any other
// error from a Sync method is an internal failure.
var ErrSource = errors.New("source error")

// sourceFailure wraps a source error so it matches ErrSource while keeping its
// message and its own chain (for example *github.RateLimitError).
type sourceFailure struct {
	what string
	err  error
}

func (f *sourceFailure) Error() string        { return f.what + ": " + f.err.Error() }
func (f *sourceFailure) Unwrap() error        { return f.err }
func (f *sourceFailure) Is(target error) bool { return target == ErrSource }

// sourceError logs a failure to reach the source at warn level and returns it
// wrapped. Nothing is stored for it.
func (e *Engine) sourceError(what string, err error, attrs ...any) error {
	e.log.Warn("sync source error", append(attrs, "step", what, "error", err.Error())...)
	return &sourceFailure{what: what, err: err}
}

// reconcileTriggers keeps the switched-on triggers of a job in step with the
// definition just saved: a trigger whose definition changed is switched off
// (a person must read the change and switch it on again) and one that is gone
// is removed. Each is audited as the system's doing.
func reconcileTriggers(ctx context.Context, tx store.DBTX, jobSourceID int64, job spec.Job, at time.Time) error {
	declared := make([]store.TriggerDefinition, 0, len(job.Triggers))
	for _, trigger := range job.Triggers {
		declared = append(declared, store.TriggerDefinition{Name: trigger.Name, Kind: trigger.On, Environment: trigger.Environment, Fingerprint: trigger.Definition(job)})
	}
	changed, err := store.ReconcileTriggers(ctx, tx, jobSourceID, declared)
	if err != nil {
		return err
	}
	for _, c := range changed {
		action := "trigger.switch_off"
		if c.Removed {
			action = "trigger.remove"
		}
		if err := audit.Record(ctx, tx, nil, at, audit.Event{Action: action, TargetType: "trigger", TargetID: strconv.FormatInt(c.ID, 10),
			Detail: map[string]any{"job": job.ID, "trigger": c.Name, "reason": c.Reason}}); err != nil {
			return err
		}
	}
	return nil
}
