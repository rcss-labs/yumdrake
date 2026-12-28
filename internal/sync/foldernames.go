package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// The job files are the source of truth for how a folder is spelled. A folder
// is never renamed to other letters than it has: only capitals change (names
// are matched ignoring case), and the folder keeps its id, so grants and jobs
// stay where they are.

type folderRename struct {
	id   int64
	name string
}

// folderSpellings is what the job files say about each folder.
type folderSpellings struct {
	// byFolder maps a folder id to each spelling its files use, and those files.
	byFolder map[int64]map[string][]store.JobSource
	// depth is the level of each folder (1 for the top level).
	depth map[int64]int
}

// collectFolderSpellings reads, from the stored last good definitions, how each
// folder is spelled. A job counts only for the folders on the path it is
// pinned in, and only when its file names exactly that path (ignoring case): a
// file that names another folder (a move waiting to be accepted) or none says
// nothing about the folders of a job that is not in it.
func collectFolderSpellings(folders []store.Folder, jobs []store.JobSource) (folderSpellings, error) {
	byID := make(map[int64]store.Folder, len(folders))
	for _, f := range folders {
		byID[f.ID] = f
	}
	out := folderSpellings{byFolder: map[int64]map[string][]store.JobSource{}, depth: map[int64]int{}}
	for _, job := range jobs {
		if job.LastGood == nil || job.FolderID == 0 {
			continue
		}
		var definition struct {
			Folder string `json:"folder"`
		}
		if err := json.Unmarshal(job.LastGood, &definition); err != nil {
			return out, fmt.Errorf("decode last good of job source %d: %w", job.ID, err)
		}
		if definition.Folder == "" {
			continue
		}
		var chain []int64 // from the top level down to the pinned folder
		for at := job.FolderID; at != 0 && len(chain) <= store.MaxFolderDepth; at = byID[at].ParentID {
			if _, ok := byID[at]; !ok {
				chain = nil
				break
			}
			chain = append([]int64{at}, chain...)
		}
		names := strings.Split(definition.Folder, "/")
		if len(chain) != len(names) {
			continue
		}
		same := true
		for i, id := range chain {
			same = same && strings.EqualFold(byID[id].Name, names[i])
		}
		if !same {
			continue
		}
		for i, id := range chain {
			if out.byFolder[id] == nil {
				out.byFolder[id] = map[string][]store.JobSource{}
			}
			out.byFolder[id][names[i]] = append(out.byFolder[id][names[i]], job)
			out.depth[id] = i + 1
		}
	}
	return out, nil
}

// sortedFolderIDs orders folder ids from the top level down, then by id.
func (s folderSpellings) sortedFolderIDs() []int64 {
	ids := make([]int64, 0, len(s.byFolder))
	for id := range s.byFolder {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if s.depth[ids[i]] != s.depth[ids[j]] {
			return s.depth[ids[i]] < s.depth[ids[j]]
		}
		return ids[i] < ids[j]
	})
	return ids
}

// planFolderRenames lists the folders whose files all agree on a spelling that
// differs from the stored name, outermost first. A folder whose files disagree
// is not in it.
func planFolderRenames(folders []store.Folder, jobs []store.JobSource) ([]folderRename, error) {
	spellings, err := collectFolderSpellings(folders, jobs)
	if err != nil {
		return nil, err
	}
	stored := make(map[int64]string, len(folders))
	for _, f := range folders {
		stored[f.ID] = f.Name
	}
	var renames []folderRename
	for _, id := range spellings.sortedFolderIDs() {
		if len(spellings.byFolder[id]) != 1 {
			continue
		}
		for name := range spellings.byFolder[id] {
			if name != stored[id] {
				renames = append(renames, folderRename{id: id, name: name})
			}
		}
	}
	return renames, nil
}

// FolderNameConflicts maps the id of each job source whose file spells one of
// its folders differently from another job's file to the warnings that job
// shows. It is computed from stored data whenever it is needed, so it can
// never be out of date.
func FolderNameConflicts(folders []store.Folder, jobs []store.JobSource) (map[int64]spec.Problems, error) {
	spellings, err := collectFolderSpellings(folders, jobs)
	if err != nil {
		return nil, err
	}
	pathOf := make(map[int64]string, len(folders))
	for _, f := range folders {
		pathOf[f.ID] = strings.Join(f.Path, "/")
	}
	out := map[int64]spec.Problems{}
	for _, id := range spellings.sortedFolderIDs() {
		if len(spellings.byFolder[id]) < 2 {
			continue
		}
		var list []spec.FolderSpelling
		var concerned []store.JobSource
		for name, files := range spellings.byFolder[id] {
			spelling := spec.FolderSpelling{Name: name}
			for _, job := range files {
				spelling.Files = append(spelling.Files, fmt.Sprintf("%s (%s)", job.Path, job.Repo))
				concerned = append(concerned, job)
			}
			list = append(list, spelling)
		}
		message := spec.FolderSpellingMessage(pathOf[id], list)
		for _, job := range concerned {
			out[job.ID] = append(out[job.ID], spec.Problem{File: job.Path, Message: message, Warning: true})
		}
	}
	return out, nil
}

// alignFolderNames renames each folder to the spelling its job files agree on.
// It works from the stored definitions, so it also fixes names that were wrong
// before this rule existed. It writes and audits nothing when no name differs.
// The caller holds the sync lock.
func (e *Engine) alignFolderNames(ctx context.Context) error {
	folders, err := store.ListFolders(ctx, e.pool)
	if err != nil {
		return err
	}
	jobs, err := store.ListJobSources(ctx, e.pool)
	if err != nil {
		return err
	}
	renames, err := planFolderRenames(folders, jobs)
	if err != nil || len(renames) == 0 {
		return err
	}
	names := make(map[int64]store.Folder, len(folders))
	for _, f := range folders {
		names[f.ID] = f
	}
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin folder rename: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	at := e.now()
	for _, r := range renames {
		old, renamed, err := store.RenameFolder(ctx, tx, r.id, r.name)
		if err != nil {
			return err
		}
		if !renamed {
			continue
		}
		f := names[r.id]
		f.Name = r.name
		names[r.id] = f
		var path []string
		for id := r.id; id != 0 && len(path) <= store.MaxFolderDepth; id = names[id].ParentID {
			path = append([]string{names[id].Name}, path...)
		}
		err = audit.Record(ctx, tx, nil, at, audit.Event{Action: "folder.rename", TargetType: "folder",
			TargetID: strconv.FormatInt(r.id, 10),
			Detail:   map[string]any{"from": old, "to": r.name, "path": strings.Join(path, "/")}})
		if err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit folder rename: %w", err)
	}
	return nil
}
