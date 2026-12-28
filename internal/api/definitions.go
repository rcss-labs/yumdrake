package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	yumsync "github.com/rcss-labs/yumdrake/internal/sync"
)

type inventoryResponse struct {
	// Commit and ActivatedAt describe the active snapshot (empty and null
	// before the first activation), so the age of the last good sync is visible.
	Commit       string               `json:"commit"`
	ActivatedAt  *time.Time           `json:"activated_at"`
	CheckedAt    *time.Time           `json:"checked_at"`
	SyncError    string               `json:"sync_error"`
	SyncErrorAt  *time.Time           `json:"sync_error_at"`
	Rejected     *rejected            `json:"rejected"`
	Environments []environmentSummary `json:"environments"`
	// Accounts groups Environments by AWS account, in order of first appearance.
	Accounts []accountSummary `json:"accounts"`
	Services []serviceSummary `json:"services"`
	// Source is the text of accounts.yaml at the active commit; empty when
	// there is no active inventory or the snapshot holds no text for it.
	Source string `json:"source"`
}

// accountSummary is an AWS account of the active inventory. Name is the name
// it is connected under in Admin, null when it is not connected.
type accountSummary struct {
	AWSAccount   string   `json:"aws_account"`
	Name         *string  `json:"name"`
	Environments []string `json:"environments"`
}

// rejected is a newer commit that failed validation; the active one stays.
type rejected struct {
	Commit   string        `json:"commit"`
	Problems spec.Problems `json:"problems"`
}

type environmentSummary struct {
	Name       string `json:"name"`
	Label      string `json:"label"`
	AWSAccount string `json:"aws_account"`
	// ConfigFallback is the effective setting, the label default applied.
	ConfigFallback bool `json:"config_fallback"`
}

// serviceSummary is a service of the inventory with everything the inventory
// page shows about it, so the page needs no request per service.
type serviceSummary struct {
	Name         string   `json:"name"`
	Environments []string `json:"environments"`
	File         string   `json:"file"`
	// Blocks holds the block of each environment in Environments.
	Blocks map[string]spec.ServiceEnv `json:"blocks"`
	// Source is the text of File at the active commit; empty for a snapshot
	// stored before the text was kept.
	Source string `json:"source"`
}

// inventoryView builds the response from the stored snapshot and status.
func (s *server) inventoryView(ctx context.Context) (inventoryResponse, spec.Inventory, store.Snapshot, bool, error) {
	status, err := store.GetInventoryStatus(ctx, s.Pool)
	if err != nil {
		return inventoryResponse{}, spec.Inventory{}, store.Snapshot{}, false, err
	}
	out := inventoryResponse{
		CheckedAt: status.CheckedAt, SyncError: status.SyncError, SyncErrorAt: status.SyncErrorAt,
		Environments: []environmentSummary{}, Accounts: []accountSummary{}, Services: []serviceSummary{},
	}
	if status.Problems != nil && status.ProblemsCommit != "" {
		var problems spec.Problems
		if err := json.Unmarshal(status.Problems, &problems); err != nil {
			return inventoryResponse{}, spec.Inventory{}, store.Snapshot{}, false, fmt.Errorf("decode inventory problems: %w", err)
		}
		if problems == nil {
			problems = spec.Problems{}
		}
		out.Rejected = &rejected{Commit: status.ProblemsCommit, Problems: problems}
	}
	snapshot, active, err := store.ActiveSnapshot(ctx, s.Pool)
	if err != nil || !active {
		return out, spec.Inventory{}, store.Snapshot{}, false, err
	}
	var inventory spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
		return inventoryResponse{}, spec.Inventory{}, store.Snapshot{}, false, fmt.Errorf("decode active inventory: %w", err)
	}
	out.Commit, out.ActivatedAt = snapshot.Commit, &snapshot.ActivatedAt
	out.Source = snapshot.Sources[yumsync.AccountsFile]
	for _, environment := range inventory.Environments {
		out.Environments = append(out.Environments, environmentSummary{
			Name: environment.Name, Label: environment.Label, AWSAccount: environment.AWSAccount,
			ConfigFallback: environment.UsesConfigFallback()})
	}
	for _, name := range inventory.ServiceNames() {
		service := inventory.Services[name]
		withEmptyLists(reflect.ValueOf(&service))
		summary := serviceSummary{Name: name, Environments: []string{}, File: service.File,
			Blocks: map[string]spec.ServiceEnv{}, Source: snapshot.Sources[service.File]}
		for _, environment := range inventory.Environments {
			if block, ok := service.Environments[environment.Name]; ok {
				summary.Blocks[environment.Name] = block
				summary.Environments = append(summary.Environments, environment.Name)
			}
		}
		out.Services = append(out.Services, summary)
	}
	return out, inventory, snapshot, true, nil
}

func (s *server) getInventory(w http.ResponseWriter, r *http.Request) {
	view, inventory, _, active, err := s.inventoryView(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	// Only this route shows account names, so the lookup stays out of inventoryView.
	if active {
		connected, err := store.ListAWSAccounts(r.Context(), s.Pool)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		view.Accounts = accountSummaries(inventory, connected)
	}
	if principal, ok := PrincipalFrom(r.Context()); !ok || !principal.Can(auth.ViewInventory, auth.Target{}) {
		view = reducedInventory(view)
	}
	writeJSON(w, http.StatusOK, view)
}

// reducedInventory is what GET /api/v1/inventory answers a caller without
// view_inventory. The pages that offer environment and account choices (runs,
// schedules, freezes, groups, overview, git sources) need only the commit, the
// environments and the accounts, so only those stay. Dropped: services (their
// blocks, vars, file names and text), source (the text of accounts.yaml),
// activated_at, checked_at, sync_error, sync_error_at and rejected (what the
// last sync found, with its problems). Dropped fields keep their empty value,
// so the JSON shape does not change.
func reducedInventory(full inventoryResponse) inventoryResponse {
	return inventoryResponse{
		Commit:       full.Commit,
		Environments: full.Environments,
		Accounts:     full.Accounts,
		Services:     []serviceSummary{},
	}
}

// accountSummaries groups the environments of the inventory by AWS account and
// names the accounts that are connected.
func accountSummaries(inventory spec.Inventory, connected []store.AWSAccount) []accountSummary {
	names := make(map[string]string, len(connected))
	for _, account := range connected {
		names[account.AccountID] = account.Name
	}
	out := []accountSummary{}
	position := map[string]int{}
	for _, environment := range inventory.Environments {
		i, seen := position[environment.AWSAccount]
		if !seen {
			summary := accountSummary{AWSAccount: environment.AWSAccount, Environments: []string{}}
			if name, ok := names[environment.AWSAccount]; ok {
				summary.Name = &name
			}
			i = len(out)
			position[environment.AWSAccount] = i
			out = append(out, summary)
		}
		out[i].Environments = append(out[i].Environments, environment.Name)
	}
	return out
}

func (s *server) getService(w http.ResponseWriter, r *http.Request) {
	_, inventory, snapshot, active, err := s.inventoryView(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	service, found := inventory.Services[r.PathValue("name")]
	if !active || !found {
		notFound(w, "service")
		return
	}
	writeJSON(w, http.StatusOK, newServiceDetail(service, snapshot))
}

// newServiceDetail is the view of one inventory entry: the same answer the
// inventory route and the service page give.
func newServiceDetail(service spec.Service, snapshot store.Snapshot) serviceDetail {
	withEmptyLists(reflect.ValueOf(&service))
	// The text comes from the same snapshot as the parsed service.
	return serviceDetail{Service: service, Source: snapshot.Sources[service.File]}
}

// serviceDetail is a service with the text of its file at the active commit
// ("" for a snapshot stored before the text was kept).
type serviceDetail struct {
	spec.Service
	Source string `json:"source"`
}

func (s *server) getInventorySource(w http.ResponseWriter, r *http.Request) {
	source, _, err := store.GetInventorySource(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	// Nothing stored reads as empty strings, so the form shows empty fields.
	writeJSON(w, http.StatusOK, sourceRequest{Repo: source.Repo, Branch: source.Branch, Path: source.Path})
}

// syncFailed handles the error of an on-demand sync and reports whether it
// wrote a response. A source error (yumsync.ErrSource) is already stored as
// sync_error and logged by the engine, and the response that follows shows it;
// anything else, including an ended request, is an internal failure.
func (s *server) syncFailed(w http.ResponseWriter, r *http.Request, err error) bool {
	if err == nil || (errors.Is(err, yumsync.ErrSource) && r.Context().Err() == nil) {
		return false
	}
	s.internalError(w, r, fmt.Errorf("on-demand sync: %w", err))
	return true
}

func (s *server) syncInventory(w http.ResponseWriter, r *http.Request) {
	if err := s.recordAudit(r.Context(), s.Pool, r, audit.Event{Action: "inventory.sync", TargetType: "inventory_source", TargetID: "inventory"}); err != nil {
		s.internalError(w, r, err)
		return
	}
	if s.syncFailed(w, r, s.Engine.SyncInventory(r.Context())) {
		return
	}
	s.getInventory(w, r)
}

// validRepo accepts "owner/name" with no spaces.
func validRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	return ok && owner != "" && name != "" && !strings.ContainsAny(repo, " \t\r\n") && strings.Count(repo, "/") == 1
}

type sourceRequest struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Path   string `json:"path"`
}

func (q sourceRequest) check() string {
	switch {
	case !validRepo(q.Repo):
		return fmt.Sprintf("repo %q must look like owner/name", q.Repo)
	case strings.TrimSpace(q.Branch) == "":
		return "branch is required"
	}
	return ""
}

func (s *server) putInventorySource(w http.ResponseWriter, r *http.Request) {
	var req sourceRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if problem := req.check(); problem != "" {
		invalid(w, problem)
		return
	}
	// Stored and synced under the sync lock, so a poll in flight cannot write a
	// status for the old source after the change. The audit entry is written in
	// the transaction that stores the source.
	source := store.InventorySource{Repo: req.Repo, Branch: req.Branch, Path: req.Path}
	record := func(ctx context.Context, tx store.DBTX) error {
		return s.recordAudit(ctx, tx, r, audit.Event{Action: "inventory.source_set", TargetType: "inventory_source", TargetID: "inventory",
			Detail: map[string]any{"repo": source.Repo, "branch": source.Branch, "path": source.Path}})
	}
	if s.syncFailed(w, r, s.Engine.SetInventorySource(r.Context(), source, record)) {
		return
	}
	s.getInventory(w, r)
}

type jobSummary struct {
	ID       int64  `json:"id"`
	JobID    string `json:"job_id"`
	Title    string `json:"title"`
	FolderID int64  `json:"folder_id"`
	Folder   string `json:"folder"`
	// PendingFolder is the folder the job's file names when it differs from the
	// folder the job is pinned in ("" when nothing is pending); see syncJob.
	PendingFolder string     `json:"pending_folder"`
	Repo          string     `json:"repo"`
	Branch        string     `json:"branch"`
	Path          string     `json:"path"`
	Runnable      bool       `json:"runnable"`
	Commit        string     `json:"commit"`
	SyncedAt      *time.Time `json:"synced_at"`
	CheckedAt     *time.Time `json:"checked_at"`
	ProblemCount  int        `json:"problem_count"`
	SyncError     string     `json:"sync_error"`
	SyncErrorAt   *time.Time `json:"sync_error_at"`
	// Services counts the distinct services the last good definition deploys
	// across its groups, and ApprovalLabels lists the environment labels that
	// need approval. Both are empty (0 and []) until the first good read.
	Services       int      `json:"services"`
	ApprovalLabels []string `json:"approval_labels"`
	// Labels are the environment labels the last good definition may run in
	// ([] until the first good read).
	Labels []string `json:"labels"`
}

type jobDetail struct {
	jobSummary
	// Definition is the last good definition (null until the first good read).
	Definition json.RawMessage `json:"definition"`
	// Source is the YAML text of the last good commit ("" until the first good read).
	Source         string        `json:"source"`
	Problems       spec.Problems `json:"problems"`
	ProblemsCommit string        `json:"problems_commit"`
}

// jobDefinitionView is the stored job as the web app and the CLI read it: lists
// are never null, and each group says whether a run must name a version for it
// (spec.Job.GroupNeedsVersion), so no client keeps its own list of actions.
func jobDefinitionView(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return raw, nil
	}
	var job spec.Job
	if err := json.Unmarshal(raw, &job); err != nil {
		return nil, fmt.Errorf("decode stored document: %w", err)
	}
	withEmptyLists(reflect.ValueOf(&job))
	type groupView struct {
		spec.Group
		NeedsVersion bool `json:"needs_version"`
	}
	groups := make([]groupView, len(job.Groups))
	for i, group := range job.Groups {
		groups[i] = groupView{Group: group, NeedsVersion: job.GroupNeedsVersion(group.ID)}
	}
	out, err := json.Marshal(struct {
		spec.Job
		Groups []groupView `json:"groups"` // shadows the embedded job's groups
	}{Job: job, Groups: groups})
	if err != nil {
		return nil, fmt.Errorf("encode stored document: %w", err)
	}
	return out, nil
}

func summarize(job store.JobSource, folderNames map[int64]string) (jobSummary, spec.Problems, error) {
	var problems spec.Problems
	if job.Problems != nil {
		if err := json.Unmarshal(job.Problems, &problems); err != nil {
			return jobSummary{}, nil, fmt.Errorf("decode problems of job source %d: %w", job.ID, err)
		}
	}
	services, approvalLabels, labels := 0, []string{}, []string{}
	if job.LastGood != nil {
		var definition spec.Job
		if err := json.Unmarshal(job.LastGood, &definition); err != nil {
			return jobSummary{}, nil, fmt.Errorf("decode last good of job source %d: %w", job.ID, err)
		}
		services = distinctServices(definition)
		labels = nonNilStrings(definition.Labels)
		if definition.Approval != nil && definition.Approval.Labels != nil {
			approvalLabels = definition.Approval.Labels
		}
	}
	return jobSummary{
		Services: services, ApprovalLabels: approvalLabels, Labels: labels,
		ID: job.ID, JobID: job.JobID, Title: job.Title, FolderID: job.FolderID, Folder: folderNames[job.FolderID], PendingFolder: job.PendingFolder,
		Repo: job.Repo, Branch: job.Branch, Path: job.Path, Runnable: job.Runnable, Commit: job.LastGoodCommit,
		SyncedAt: job.SyncedAt, CheckedAt: job.CheckedAt, ProblemCount: len(problems.WithoutWarnings()),
		SyncError: job.SyncError, SyncErrorAt: job.SyncErrorAt,
	}, problems, nil
}

// distinctServices counts the services named by any group once.
func distinctServices(job spec.Job) int {
	seen := map[string]bool{}
	for _, group := range job.Groups {
		for _, name := range group.Services {
			seen[name] = true
		}
	}
	return len(seen)
}

func (s *server) folderNames(ctx context.Context) (map[int64]string, error) {
	folders, err := store.ListFolders(ctx, s.Pool)
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(folders))
	for _, f := range folders {
		names[f.ID] = strings.Join(f.Path, "/") // "Backend/Payments"
	}
	return names, nil
}

// detail loads one job source with its folder name.
func (s *server) detail(ctx context.Context, id int64) (jobDetail, error) {
	job, err := store.GetJobSource(ctx, s.Pool, id)
	if err != nil {
		return jobDetail{}, err
	}
	names, err := s.folderNames(ctx)
	if err != nil {
		return jobDetail{}, err
	}
	summary, problems, err := summarize(job, names)
	if err != nil {
		return jobDetail{}, err
	}
	if problems == nil {
		problems = spec.Problems{}
	}
	// Computed now, from stored data, so it can never be out of date; a
	// warning is not counted in problem_count.
	spellings, err := s.folderSpellingWarnings(ctx, id)
	if err != nil {
		return jobDetail{}, err
	}
	problems = append(problems, spellings...)
	definition, err := jobDefinitionView(job.LastGood)
	if err != nil {
		return jobDetail{}, fmt.Errorf("job source %d: %w", id, err)
	}
	return jobDetail{jobSummary: summary, Definition: definition, Source: job.LastGoodSource, Problems: problems, ProblemsCommit: job.ProblemsCommit}, nil
}

// folderSpellingWarnings are the warnings of a job whose file spells one of its
// folders differently from another job's file (see yumsync.FolderNameConflicts).
func (s *server) folderSpellingWarnings(ctx context.Context, jobSourceID int64) (spec.Problems, error) {
	folders, err := store.ListFolders(ctx, s.Pool)
	if err != nil {
		return nil, err
	}
	jobs, err := store.ListJobSources(ctx, s.Pool)
	if err != nil {
		return nil, err
	}
	conflicts, err := yumsync.FolderNameConflicts(folders, jobs)
	if err != nil {
		return nil, err
	}
	return conflicts[jobSourceID], nil
}

// respondDetail writes the job source id, or 404 when it does not exist.
func (s *server) respondDetail(w http.ResponseWriter, r *http.Request, id int64, status int) {
	detail, err := s.detail(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "job")
	case err != nil:
		s.internalError(w, r, err)
	default:
		writeJSON(w, status, detail)
	}
}

func (s *server) listJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := store.ListJobSources(r.Context(), s.Pool)
	if err == nil {
		var names map[int64]string
		if names, err = s.folderNames(r.Context()); err == nil {
			out := make([]jobSummary, 0, len(jobs))
			for _, job := range jobs {
				var summary jobSummary
				if summary, _, err = summarize(job, names); err != nil {
					break
				}
				out = append(out, summary)
			}
			if err == nil {
				writeJSON(w, http.StatusOK, map[string]any{"jobs": out})
				return
			}
		}
	}
	s.internalError(w, r, err)
}

// jobFromPath resolves the {id} of a /jobs/{id} route: a job's text id (the
// `job:` line of its file) first, and only when no job has that id and the
// segment is all digits, the row number older clients and the CLI send. It
// writes the 404 or 500 itself and reports whether it found the job.
func (s *server) jobFromPath(w http.ResponseWriter, r *http.Request) (store.JobSource, bool) {
	job, err := s.jobByRef(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "job")
		return store.JobSource{}, false
	case err != nil:
		s.internalError(w, r, err)
		return store.JobSource{}, false
	}
	return job, true
}

// isDigits reports whether s is only ASCII digits (no sign, no spaces).
func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func (s *server) getJob(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	s.respondDetail(w, r, job.ID, http.StatusOK)
}

// branchMayHoldJobs checks the branch a job file is read from. Only an
// administrator may use a branch that anyone with write access can change;
// everyone else needs a protected one. It answers the request and returns false
// when the branch may not be used; otherwise it returns what the audit entry
// records as branch_protected.
func (s *server) branchMayHoldJobs(w http.ResponseWriter, r *http.Request, req sourceRequest) (any, bool) {
	if isAdmin(r) {
		return "not_checked", true
	}
	protected, err := s.Engine.BranchProtected(r.Context(), req.Repo, req.Branch)
	switch {
	case errors.Is(err, github.ErrNotFound):
		invalid(w, fmt.Sprintf("branch %s not found in %s", req.Branch, req.Repo))
		return nil, false
	case errors.Is(err, yumsync.ErrSource) && r.Context().Err() == nil:
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "GitHub could not be reached to check the branch protection; try again")
		return nil, false
	case err != nil:
		s.internalError(w, r, fmt.Errorf("check branch protection: %w", err))
		return nil, false
	case !protected:
		invalid(w, fmt.Sprintf("branch %s of %s is not protected: protect it on GitHub or ask an administrator to register it", req.Branch, req.Repo))
		return nil, false
	}
	return true, true
}

// readJobFileID reads the job's own id and folder from the file. A job without
// an id would have no address, so nothing is stored for a file that has none:
// it answers 422 with the file's problems and returns false.
func (s *server) readJobFileID(w http.ResponseWriter, r *http.Request, req sourceRequest) (jobID, fileFolder string, ok bool) {
	jobID, fileFolder, fileProblems, err := s.Engine.ReadJobID(r.Context(), req.Repo, req.Branch, req.Path)
	switch {
	case errors.Is(err, yumsync.ErrSource) && r.Context().Err() == nil:
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "GitHub could not be reached to read the job file; try again")
		return "", "", false
	case err != nil:
		s.internalError(w, r, fmt.Errorf("read job file: %w", err))
		return "", "", false
	case jobID == "":
		var body problemsBody
		body.Error.Code, body.Error.Message, body.Error.Problems = codeInvalid,
			"the file cannot be registered: it must be a readable job file with a valid job id", fileProblems
		writeJSON(w, http.StatusUnprocessableEntity, body)
		return "", "", false
	}
	return jobID, fileFolder, true
}

// registerJob tracks a job file. Its folder is not part of the request: it is
// read from the file's `folder:` (created if needed) and pinned, so a later
// change of that line does not move the job (see syncJob).
func (s *server) registerJob(w http.ResponseWriter, r *http.Request) {
	var req sourceRequest
	if !decodeBody(w, r, &req) {
		return
	}
	recorder := &refusalRecorder{ResponseWriter: w}
	w = recorder
	var jobID string
	registered := false
	defer func() {
		if !registered && isRegisterRefusal(recorder.status) {
			s.auditRegisterRefusal(r, req, jobID, recorder.status, recorder.reason)
		}
	}()
	if problem := req.check(); problem != "" {
		invalid(w, problem)
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		invalid(w, "path is required")
		return
	}
	protection, ok := s.branchMayHoldJobs(w, r, req)
	if !ok {
		return
	}
	var fileFolder string
	jobID, fileFolder, ok = s.readJobFileID(w, r, req)
	if !ok {
		return
	}
	switch owner, err := store.GetJobSourceByJobID(r.Context(), s.Pool, jobID); {
	case err == nil && owner.Repo == req.Repo && owner.Branch == req.Branch && owner.Path == req.Path:
		writeError(w, http.StatusConflict, codeConflict,
			fmt.Sprintf("%s on branch %s at %s is already registered", req.Repo, req.Branch, req.Path))
		return
	case err == nil:
		writeError(w, http.StatusConflict, codeConflict,
			fmt.Sprintf("job id %q is already used by %s on branch %s at %s", jobID, owner.Repo, owner.Branch, owner.Path))
		return
	case !errors.Is(err, store.ErrNotFound):
		s.internalError(w, r, err)
		return
	}
	// The folder the file names becomes the job's pinned folder, so registering
	// takes manage_jobs on that folder (or, for one that does not exist yet, on
	// the deepest existing folder above it; at the top level that is an
	// unscoped grant). A file that names no usable folder (it has other
	// problems) is registered without one; its first good read places it.
	var folderPath []string
	if fileFolder != "" {
		folderPath = strings.Split(fileFolder, "/")
		folders, err := store.ListFolders(r.Context(), s.Pool)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		named, nearest := store.LocateFolderPath(folders, folderPath)
		if principal, _ := PrincipalFrom(r.Context()); !mayManageJobsIn(principal, max(named, nearest)) {
			writeError(w, http.StatusForbidden, codeForbidden,
				fmt.Sprintf("you may not manage jobs in folder %s, which the file names", fileFolder))
			return
		}
	}
	var created store.JobSource
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var folderID int64
		if folderPath != nil {
			var madeFolders []store.Folder
			var err error
			folderID, madeFolders, err = store.EnsureFolderPath(ctx, tx, folderPath)
			if err != nil {
				return audit.Event{}, err
			}
			for _, f := range madeFolders {
				detail := map[string]any{"name": f.Name, "path": strings.Join(f.Path, "/")}
				if f.ParentID != 0 {
					detail["parent_id"] = f.ParentID
				}
				if err := s.recordAudit(ctx, tx, r, audit.Event{Action: "folder.create", TargetType: "folder",
					TargetID: strconv.FormatInt(f.ID, 10), Detail: detail}); err != nil {
					return audit.Event{}, err
				}
			}
		}
		var err error
		created, err = store.CreateJobSource(ctx, tx, store.JobSource{FolderID: folderID, Repo: req.Repo, Branch: req.Branch, Path: req.Path, JobID: jobID})
		return audit.Event{Action: "job.register", TargetType: "job_source", TargetID: strconv.FormatInt(created.ID, 10),
			Detail: map[string]any{"repo": req.Repo, "branch": req.Branch, "path": req.Path,
				"branch_protected": protection}}, err
	})
	switch {
	case errors.Is(err, store.ErrDuplicate):
		// Another registration got in between the check above and the insert. Either the same file or the
		// same job id was taken; say which when the id's owner can be found.
		if owner, lookupErr := store.GetJobSourceByJobID(r.Context(), s.Pool, jobID); lookupErr == nil &&
			(owner.Repo != req.Repo || owner.Branch != req.Branch || owner.Path != req.Path) {
			writeError(w, http.StatusConflict, codeConflict,
				fmt.Sprintf("job id %q is already used by %s on branch %s at %s", jobID, owner.Repo, owner.Branch, owner.Path))
			return
		}
		writeError(w, http.StatusConflict, codeConflict,
			fmt.Sprintf("%s on branch %s at %s is already registered", req.Repo, req.Branch, req.Path))
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	registered = true
	if s.syncFailed(w, r, s.Engine.SyncJob(r.Context(), created.ID)) {
		return
	}
	s.respondDetail(w, r, created.ID, http.StatusCreated)
}

// folderMoveView tells a person who pressed Sync what happened to the folder
// the job's file names: the job moved there, or it stays and why.
type folderMoveView struct {
	Status string `json:"status"` // "moved" or "pending"
	Folder string `json:"folder"` // the folder the file names
	Reason string `json:"reason,omitempty"`
}

// syncJob reads the job's file now. It is also how a folder move is accepted:
// when the file names another folder than the one the job is pinned in, the job
// moves only if the caller may manage jobs in both folders; otherwise the sync
// does everything else and the response says the move is still pending.
func (s *server) syncJob(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	if !mayManageJobsIn(principal, job.FolderID) {
		writeError(w, http.StatusForbidden, codeForbidden, "you do not have permission to do this")
		return
	}
	id := job.ID
	if err := s.recordAudit(r.Context(), s.Pool, r, audit.Event{Action: "job.sync", TargetType: "job_source", TargetID: strconv.FormatInt(id, 10)}); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.syncAndRespond(w, r, id, principal)
}

// syncAndRespond reads the job's file now, accepting a folder move the caller
// may make, and answers with the job detail and what happened to the folder.
func (s *server) syncAndRespond(w http.ResponseWriter, r *http.Request, id int64, principal auth.Principal) {
	outcome, err := s.Engine.SyncJobAcceptingMove(r.Context(), id, yumsync.MoveAcceptance{Actor: principal, MayMove: mayMoveJob(principal)})
	if s.syncFailed(w, r, err) {
		return
	}
	detail, err := s.detail(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "job")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	body := struct {
		jobDetail
		FolderMove *folderMoveView `json:"folder_move,omitempty"`
	}{jobDetail: detail}
	switch {
	case outcome.Moved:
		body.FolderMove = &folderMoveView{Status: "moved", Folder: detail.Folder}
	case outcome.Pending != "":
		body.FolderMove = &folderMoveView{Status: "pending", Folder: outcome.Pending, Reason: outcome.Reason}
	}
	writeJSON(w, http.StatusOK, body)
}

// changeJobSource points a registered job at another file: a file that moved,
// another branch or another repository. The checks are those of registering.
// When the new file declares another job id the job takes it: its address
// changes and its runs, schedules and triggers stay with it.
func (s *server) changeJobSource(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	if !mayManageJobsIn(principal, job.FolderID) {
		writeError(w, http.StatusForbidden, codeForbidden, "you do not have permission to do this")
		return
	}
	var req sourceRequest
	if !decodeBody(w, r, &req) {
		return
	}
	req.Repo, req.Branch, req.Path = strings.TrimSpace(req.Repo), strings.TrimSpace(req.Branch), strings.TrimSpace(req.Path)
	if problem := req.check(); problem != "" {
		invalid(w, problem)
		return
	}
	if req.Path == "" {
		invalid(w, "path is required")
		return
	}
	if req.Repo == job.Repo && req.Branch == job.Branch && req.Path == job.Path {
		s.respondDetail(w, r, job.ID, http.StatusOK)
		return
	}
	protection, ok := s.branchMayHoldJobs(w, r, req)
	if !ok {
		return
	}
	jobID, _, ok := s.readJobFileID(w, r, req)
	if !ok {
		return
	}
	taken := func(owner store.JobSource) {
		writeError(w, http.StatusConflict, codeConflict,
			fmt.Sprintf("job id %q is already used by %s on branch %s at %s", jobID, owner.Repo, owner.Branch, owner.Path))
	}
	switch owner, err := store.GetJobSourceByJobID(r.Context(), s.Pool, jobID); {
	case err == nil && owner.ID != job.ID:
		taken(owner)
		return
	case err != nil && !errors.Is(err, store.ErrNotFound):
		s.internalError(w, r, err)
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		err := store.UpdateJobSourceLocation(ctx, tx, job.ID, req.Repo, req.Branch, req.Path, jobID)
		return audit.Event{Action: "job.source_change", TargetType: "job_source", TargetID: strconv.FormatInt(job.ID, 10),
			Detail: map[string]any{
				"from":             map[string]any{"repo": job.Repo, "branch": job.Branch, "path": job.Path, "job_id": job.JobID},
				"to":               map[string]any{"repo": req.Repo, "branch": req.Branch, "path": req.Path, "job_id": jobID},
				"branch_protected": protection,
			}}, err
	})
	switch {
	case errors.Is(err, store.ErrDuplicate):
		// Either the place or the job id was taken; say which when the id's owner is another job.
		if owner, lookupErr := store.GetJobSourceByJobID(r.Context(), s.Pool, jobID); lookupErr == nil && owner.ID != job.ID {
			taken(owner)
			return
		}
		writeError(w, http.StatusConflict, codeConflict,
			fmt.Sprintf("%s on branch %s at %s is already registered", req.Repo, req.Branch, req.Path))
		return
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "job")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	s.syncAndRespond(w, r, job.ID, principal)
}

// deleteJob removes a job with everything of it: its schedules, its triggers
// and every run with its history. Only the audit log keeps a record. A run
// that has not ended blocks it.
func (s *server) deleteJob(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	if !mayManageJobsIn(principal, job.FolderID) {
		writeError(w, http.StatusForbidden, codeForbidden, "you do not have permission to do this")
		return
	}
	var removed store.JobDeletion
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		removed, err = store.DeleteJobSource(ctx, tx, job.ID)
		return audit.Event{Action: "job.delete", TargetType: "job_source", TargetID: strconv.FormatInt(job.ID, 10),
			Detail: map[string]any{
				"job_id": job.JobID, "title": job.Title, "repo": job.Repo, "branch": job.Branch, "path": job.Path,
				"runs": removed.Runs, "schedules": removed.Schedules, "triggers": removed.Triggers,
			}}, err
	})
	switch {
	case errors.Is(err, store.ErrJobBusy):
		writeError(w, http.StatusConflict, codeConflict, "the job has a run that has not ended: wait for it or cancel it, then delete the job")
		return
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "job")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	// The archived logs of the removed runs are objects outside the database. Their records are gone, so a
	// failure here leaves files nobody reads, not a broken job: it is logged and the delete stands.
	if failed := s.Logs.DeleteArchives(r.Context(), removed.LogArchiveKeys); failed != nil {
		slog.WarnContext(r.Context(), "delete job: archived logs left behind", "job", job.JobID, "error", failed)
	}
	w.WriteHeader(http.StatusNoContent)
}
