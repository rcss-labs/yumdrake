package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Bounds of the run-changes answer: each section lists at most this many fields or commits, each value at most this
// many characters. The answer says how many it left out.
const (
	runChangesMaxFields  = 100
	runChangesValueChars = 200
	runChangesMaxCommits = 20
	// runChangesCommitWait bounds the one call to GitHub; the rest of the answer does not wait for longer.
	runChangesCommitWait = 10 * time.Second
)

// CommitLister reads the history of one file of a repository. *github.Client satisfies it.
type CommitLister interface {
	ListCommits(ctx context.Context, repo, path, sha string, since time.Time, limit int) ([]github.Commit, error)
}

type changedField struct {
	Path string `json:"path"`
	From string `json:"from"`
	To   string `json:"to"`
}

type serviceChange struct {
	Service         string `json:"service"`
	VersionFrom     string `json:"version_from"`
	VersionTo       string `json:"version_to"`
	ImageDigestFrom string `json:"image_digest_from"`
	ImageDigestTo   string `json:"image_digest_to"`
}

type configChange struct {
	Service    string `json:"service"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	SHAFrom    string `json:"sha_from"`
	SHATo      string `json:"sha_to"`
	BranchFrom string `json:"branch_from"`
	BranchTo   string `json:"branch_to"`
	CommitFrom string `json:"commit_from"`
	CommitTo   string `json:"commit_to"`
}

type inputChange struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
}

type commitView struct {
	SHA     string    `json:"sha"`
	Author  string    `json:"author"`
	Date    time.Time `json:"date"`
	Message string    `json:"message"`
}

type runsBetweenView struct {
	Count  int `json:"count"`
	Failed int `json:"failed"`
}

type jobChangesView struct {
	CommitFrom string         `json:"commit_from"`
	CommitTo   string         `json:"commit_to"`
	Repo       string         `json:"repo,omitempty"`
	Path       string         `json:"path,omitempty"`
	CompareURL string         `json:"compare_url,omitempty"`
	Fields     []changedField `json:"fields"`
	// FieldsOmitted counts the changed fields beyond the bound.
	FieldsOmitted int          `json:"fields_omitted,omitempty"`
	Commits       []commitView `json:"commits"`
	// CommitsError says why the commits are missing: no GitHub connection, or GitHub did not answer.
	CommitsError string `json:"commits_error,omitempty"`
}

type inventoryChangesView struct {
	CommitFrom    string         `json:"commit_from"`
	CommitTo      string         `json:"commit_to"`
	Fields        []changedField `json:"fields"`
	FieldsOmitted int            `json:"fields_omitted,omitempty"`
}

// personsView says who started and who approved one run.
type personsView struct {
	RequestedBy string `json:"requested_by"`
	Via         string `json:"via"`
	ApprovedBy  string `json:"approved_by"`
}

type peopleView struct {
	Base personsView `json:"base"`
	Run  personsView `json:"run"`
}

type runnersView struct {
	Base []string `json:"base"`
	Run  []string `json:"run"`
}

// runChangesView is the answer of GET /api/v1/runs/{id}/changes: what differs between a run and the run before it
// that worked. A section is left out when nothing differs in it.
type runChangesView struct {
	RunID     int64  `json:"run_id"`
	Label     string `json:"label"`
	BaseRunID int64  `json:"base_run_id,omitempty"`
	BaseFound bool   `json:"base_found"`
	// BaseNote says why there is no base run to compare with.
	BaseNote         string                `json:"base_note,omitempty"`
	RunsBetween      *runsBetweenView      `json:"runs_between,omitempty"`
	Job              *jobChangesView       `json:"job,omitempty"`
	Inventory        *inventoryChangesView `json:"inventory,omitempty"`
	Services         []serviceChange       `json:"services,omitempty"`
	Config           []configChange        `json:"config,omitempty"`
	ConfigOmitted    int                   `json:"config_omitted,omitempty"`
	Inputs           []inputChange         `json:"inputs,omitempty"`
	SelectionChanged bool                  `json:"selection_changed,omitempty"`
	People           *peopleView           `json:"people,omitempty"`
	Runners          *runnersView          `json:"runners,omitempty"`
}

// flattenDocument writes every scalar of a decoded JSON value into out, keyed by its path ("steps[0].use").
func flattenDocument(prefix string, value any, out map[string]string) {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			path := key
			if prefix != "" {
				path = prefix + "." + key
			}
			flattenDocument(path, item, out)
		}
	case []any:
		for i, item := range typed {
			flattenDocument(prefix+"["+strconv.Itoa(i)+"]", item, out)
		}
	case nil:
		out[prefix] = ""
	case string:
		out[prefix] = typed
	case float64:
		out[prefix] = strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		out[prefix] = fmt.Sprint(typed)
	}
}

func flatDocument(raw []byte) map[string]string {
	out := map[string]string{}
	var decoded any
	if len(raw) > 0 && json.Unmarshal(raw, &decoded) == nil {
		flattenDocument("", decoded, out)
	}
	return out
}

func clipValue(s string) string {
	if utf8.RuneCountInString(s) <= runChangesValueChars {
		return s
	}
	return string([]rune(s)[:runChangesValueChars]) + "…"
}

// diffDocuments lists the paths whose value differs between two JSON documents, sorted by path. A path only one
// document has shows "" on the other side. At most runChangesMaxFields are returned; omitted counts the rest.
func diffDocuments(from, to []byte) (fields []changedField, omitted int) {
	was, now := flatDocument(from), flatDocument(to)
	paths := make([]string, 0, len(now))
	for path := range now {
		paths = append(paths, path)
	}
	for path := range was {
		if _, ok := now[path]; !ok {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	fields = []changedField{}
	for _, path := range paths {
		before, hadBefore := was[path]
		after, hasNow := now[path]
		if hadBefore && hasNow && before == after {
			continue
		}
		if len(fields) == runChangesMaxFields {
			omitted++
			continue
		}
		fields = append(fields, changedField{Path: path, From: clipValue(before), To: clipValue(after)})
	}
	return fields, omitted
}

func decodeManifest(raw []byte) manifest.Manifest {
	var m manifest.Manifest
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

// diffManifests compares the services the two manifests pin: their versions and image digests, and per service the
// config files whose content, branch or commit differs. A service only one run has shows "" on the other side.
func diffManifests(base, run []byte) (services []serviceChange, config []configChange) {
	was, now := decodeManifest(base), decodeManifest(run)
	byName := func(m manifest.Manifest) map[string]manifest.Service {
		out := map[string]manifest.Service{}
		for _, s := range m.Services {
			out[s.Name] = s
		}
		return out
	}
	wasBy, nowBy := byName(was), byName(now)
	names := make([]string, 0, len(nowBy))
	for name := range nowBy {
		names = append(names, name)
	}
	for name := range wasBy {
		if _, ok := nowBy[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		before, after := wasBy[name], nowBy[name]
		if before.Version != after.Version || before.ImageDigest != after.ImageDigest {
			services = append(services, serviceChange{
				Service: name, VersionFrom: before.Version, VersionTo: after.Version,
				ImageDigestFrom: before.ImageDigest, ImageDigestTo: after.ImageDigest,
			})
		}
		type fileKey struct{ kind, name string }
		files := map[fileKey][2]manifest.ConfigItem{}
		var keys []fileKey
		note := func(item manifest.ConfigItem, side int) {
			key := fileKey{item.Kind, item.Name}
			pair, seen := files[key]
			if !seen {
				keys = append(keys, key)
			}
			pair[side] = item
			files[key] = pair
		}
		for _, item := range before.Config {
			note(item, 0)
		}
		for _, item := range after.Config {
			note(item, 1)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].kind != keys[j].kind {
				return keys[i].kind < keys[j].kind
			}
			return keys[i].name < keys[j].name
		})
		for _, key := range keys {
			pair := files[key]
			from, to := pair[0], pair[1]
			if from.SHA256 == to.SHA256 && from.Branch == to.Branch && from.Commit == to.Commit {
				continue
			}
			config = append(config, configChange{
				Service: name, Kind: key.kind, Name: key.name, SHAFrom: from.SHA256, SHATo: to.SHA256,
				BranchFrom: from.Branch, BranchTo: to.Branch, CommitFrom: from.Commit, CommitTo: to.Commit,
			})
		}
	}
	return services, config
}

// diffInputs compares the answers of the two runs as the run page shows them (shapeInputs), by input name. An
// input only one run has shows "" on the other side.
func diffInputs(baseSnapshot, baseInputs, runSnapshot, runInputs []byte) []inputChange {
	was, now := map[string]string{}, map[string]string{}
	for _, v := range shapeInputs(baseSnapshot, baseInputs) {
		was[v.Name] = v.Value
	}
	for _, v := range shapeInputs(runSnapshot, runInputs) {
		now[v.Name] = v.Value
	}
	names := make([]string, 0, len(now))
	for name := range now {
		names = append(names, name)
	}
	for name := range was {
		if _, ok := now[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var changes []inputChange
	for _, name := range names {
		before, hadBefore := was[name]
		after, hasNow := now[name]
		if hadBefore && hasNow && before == after {
			continue
		}
		changes = append(changes, inputChange{Name: name, From: clipValue(before), To: clipValue(after)})
	}
	return changes
}

// mayReadBaseRun answers for the other run the changes are measured against. A person who may see the run may see
// it. The assistant, which already passed the gate for the run in the path, must also be allowed by the person's
// use_assistant grant and the data policy of the base run's label.
func (s *server) mayReadBaseRun(w http.ResponseWriter, r *http.Request, principal auth.Principal, base store.Run) (bool, error) {
	if principal.Via != auth.ViaAssistant {
		return true, nil
	}
	if !principal.Can(auth.UseAssistant, targetOfRun(base)) {
		forbidden(w)
		return false, nil
	}
	ctx := r.Context()
	request, err := store.AssistantRequestByID(ctx, s.Pool, principal.AssistantRequestID)
	if err != nil {
		return false, err
	}
	settings, err := store.LoadAssistantSettings(ctx, s.Pool)
	if err != nil {
		return false, err
	}
	send := assistantproxy.PolicyFor(settings.Policy, base.Label).Send
	if !assistantproxy.Allows(send, request.Provider) {
		writeError(w, http.StatusForbidden, codeDataPolicy, assistantproxy.Refusal(base.Label, send, request.Provider))
		return false, nil
	}
	return true, nil
}

// getRunChanges serves GET /api/v1/runs/{id}/changes?since={run id}: what differs between the run and the newest
// earlier deploy of the same job and environment that succeeded, or the run named by since.
func (s *server) getRunChanges(w http.ResponseWriter, r *http.Request) {
	run, ok := s.runFromPath(w, r)
	if !ok {
		return
	}
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	view := runChangesView{RunID: run.ID, Label: run.Label}
	since, hasSince, ok := intParam(w, r, "since", 1)
	if !ok {
		return
	}
	var base store.Run
	if hasSince {
		var err error
		base, err = store.GetRun(ctx, s.Pool, since)
		switch {
		case errors.Is(err, store.ErrNotFound):
			notFound(w, "run")
			return
		case err != nil:
			s.internalError(w, r, err)
			return
		case base.ID == run.ID:
			invalid(w, "since must be a different run")
			return
		}
		view.BaseFound = true
	} else {
		found := false
		var err error
		if base, found, err = store.LastSucceededRun(ctx, s.Pool, run); err != nil {
			s.internalError(w, r, err)
			return
		}
		view.BaseFound = found
		if !found {
			view.BaseNote = "no earlier run of this job in this environment succeeded"
			writeJSON(w, http.StatusOK, view)
			return
		}
	}
	if allowed, err := s.mayReadBaseRun(w, r, principal, base); err != nil {
		s.internalError(w, r, err)
		return
	} else if !allowed {
		return
	}
	view.BaseRunID = base.ID
	if err := s.fillRunChanges(ctx, &view, base, run); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *server) fillRunChanges(ctx context.Context, view *runChangesView, base, run store.Run) error {
	if run.JobSourceID == base.JobSourceID && run.Environment == base.Environment {
		lo, hi := min(base.ID, run.ID), max(base.ID, run.ID)
		count, failed, err := store.RunsBetween(ctx, s.Pool, run.JobSourceID, run.Environment, lo, hi)
		if err != nil {
			return err
		}
		if count > 0 {
			view.RunsBetween = &runsBetweenView{Count: count, Failed: failed}
		}
	}
	jobFields, jobOmitted := diffDocuments(base.JobSnapshot, run.JobSnapshot)
	if run.JobCommit != base.JobCommit || len(jobFields) > 0 {
		job := &jobChangesView{CommitFrom: base.JobCommit, CommitTo: run.JobCommit, Fields: jobFields, FieldsOmitted: jobOmitted, Commits: []commitView{}}
		s.fillJobCommits(ctx, job, base, run)
		view.Job = job
	}
	if run.InventorySnapshotID != base.InventorySnapshotID {
		was, err := store.SnapshotByID(ctx, s.Pool, base.InventorySnapshotID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		now, err := store.SnapshotByID(ctx, s.Pool, run.InventorySnapshotID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		fields, omitted := diffDocuments(was.Inventory, now.Inventory)
		if len(fields) > 0 || run.InventoryCommit != base.InventoryCommit {
			view.Inventory = &inventoryChangesView{CommitFrom: base.InventoryCommit, CommitTo: run.InventoryCommit, Fields: fields, FieldsOmitted: omitted}
		}
	}
	view.Services, view.Config = diffManifests(base.Manifest, run.Manifest)
	if len(view.Config) > runChangesMaxFields {
		view.ConfigOmitted = len(view.Config) - runChangesMaxFields
		view.Config = view.Config[:runChangesMaxFields]
	}
	if len(view.Services) > runChangesMaxFields {
		view.Services = view.Services[:runChangesMaxFields]
	}
	view.Inputs = diffInputs(base.JobSnapshot, base.Inputs, run.JobSnapshot, run.Inputs)
	view.SelectionChanged = !reflect.DeepEqual(shapeSelection(base.Kind, base.Selection), shapeSelection(run.Kind, run.Selection))

	people, err := s.runChangesPeople(ctx, base, run)
	if err != nil {
		return err
	}
	view.People = people
	baseRunners, runRunners, err := s.runnersOf(ctx, base.ID, run.ID)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(baseRunners, runRunners) {
		view.Runners = &runnersView{Base: baseRunners, Run: runRunners}
	}
	return nil
}

// fillJobCommits adds the commits that touched the job file between the two runs. GitHub is read once; when it
// cannot be, CommitsError says why and the rest of the answer stands.
func (s *server) fillJobCommits(ctx context.Context, job *jobChangesView, base, run store.Run) {
	source, err := store.GetJobSource(ctx, s.Pool, run.JobSourceID)
	if err != nil {
		job.CommitsError = "the job's repository is not known"
		return
	}
	job.Repo, job.Path = source.Repo, source.Path
	if base.JobCommit != "" && run.JobCommit != "" && base.JobCommit != run.JobCommit {
		job.CompareURL = "https://github.com/" + source.Repo + "/compare/" + base.JobCommit + "..." + run.JobCommit
	}
	if base.JobCommit == run.JobCommit {
		return
	}
	if s.GitHubCommits == nil {
		job.CommitsError = "no GitHub connection is available to list the commits"
		return
	}
	owner, _, _ := strings.Cut(source.Repo, "/")
	lister, err := s.GitHubCommits(ctx, owner)
	if err != nil || lister == nil {
		job.CommitsError = "no GitHub connection is available to list the commits"
		return
	}
	callCtx, cancel := context.WithTimeout(ctx, runChangesCommitWait)
	defer cancel()
	newer, older := run, base
	if base.ID > run.ID {
		newer, older = base, run
	}
	// The history is read from the newer run's commit, from the time the older run was made: commits before it were
	// already there when that run read the file.
	commits, err := lister.ListCommits(callCtx, source.Repo, source.Path, newer.JobCommit, older.CreatedAt, runChangesMaxCommits+1)
	if err != nil {
		job.CommitsError = "GitHub did not list the commits"
		return
	}
	for _, c := range commits {
		if c.SHA == older.JobCommit {
			continue
		}
		if len(job.Commits) == runChangesMaxCommits {
			break
		}
		first, _, _ := strings.Cut(c.Message, "\n")
		job.Commits = append(job.Commits, commitView{SHA: c.SHA, Author: c.Author, Date: c.Date, Message: clipValue(first)})
	}
}

// runChangesPeople names who started and who approved each of the two runs.
func (s *server) runChangesPeople(ctx context.Context, base, run store.Run) (*peopleView, error) {
	names := map[int64]string{}
	one := func(r store.Run) (personsView, error) {
		out := personsView{Via: r.Via}
		var err error
		if out.RequestedBy, err = s.personName(ctx, names, r.RequestedBy); err != nil {
			return out, err
		}
		approval, asked, err := store.LatestApproval(ctx, s.Pool, r.ID)
		if err != nil {
			return out, err
		}
		if asked && approval.Decision == "approved" && approval.DecidedBy != nil {
			out.ApprovedBy, err = s.personName(ctx, names, *approval.DecidedBy)
		}
		return out, err
	}
	baseView, err := one(base)
	if err != nil {
		return nil, err
	}
	runView, err := one(run)
	if err != nil {
		return nil, err
	}
	return &peopleView{Base: baseView, Run: runView}, nil
}

// runnersOf lists the runners that took legs of each run, sorted.
func (s *server) runnersOf(ctx context.Context, baseID, runID int64) (base, run []string, err error) {
	legs, err := store.LegsOfRuns(ctx, s.Pool, []int64{baseID, runID})
	if err != nil {
		return nil, nil, err
	}
	seen := map[int64]map[string]bool{baseID: {}, runID: {}}
	for _, leg := range legs {
		if leg.RunnerID != "" {
			seen[leg.RunID][leg.RunnerID] = true
		}
	}
	list := func(set map[string]bool) []string {
		out := make([]string, 0, len(set))
		for id := range set {
			out = append(out, id)
		}
		sort.Strings(out)
		return out
	}
	return list(seen[baseID]), list(seen[runID]), nil
}
