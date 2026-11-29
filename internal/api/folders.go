package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

type folderResponse struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// ParentID is the folder this one sits in; null for a top-level folder.
	ParentID *int64 `json:"parent_id"`
	// Path is the names from the top-level folder down to this folder, itself included.
	Path []string `json:"path"`
}

func folderView(f store.Folder) folderResponse {
	out := folderResponse{ID: f.ID, Name: f.Name, Path: f.Path}
	if out.Path == nil {
		out.Path = []string{}
	}
	if f.ParentID != 0 {
		parent := f.ParentID
		out.ParentID = &parent
	}
	return out
}

func (s *server) listFolders(w http.ResponseWriter, r *http.Request) {
	folders, err := store.ListFolders(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]folderResponse, 0, len(folders))
	for _, f := range folders {
		out = append(out, folderView(f))
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": out})
}

const maxFolderNameLength = 100

// createFolder makes a top-level folder (manage_jobs) or a folder inside
// parent_id (manage_jobs on that parent, which a grant on one of its ancestors
// also gives). The route itself asks only for view because a grant limited to a
// folder cannot pass a check that names no folder.
func (s *server) createFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name     string `json:"name"`
		ParentID *int64 `json:"parent_id"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > maxFolderNameLength {
		invalid(w, fmt.Sprintf("name is required and at most %d characters", maxFolderNameLength))
		return
	}
	var parentID int64
	if req.ParentID != nil {
		if *req.ParentID <= 0 {
			invalid(w, "parent_id must be a folder id, or left out for a top-level folder")
			return
		}
		parentID = *req.ParentID
	}
	principal, ok := PrincipalFrom(r.Context())
	if !ok || !principal.Can(auth.ManageJobs, auth.Target{FolderID: parentID}) {
		forbidden(w)
		return
	}
	var folder store.Folder
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		folder, err = store.CreateFolderUnder(ctx, tx, name, parentID)
		detail := map[string]any{"name": name}
		if parentID != 0 {
			detail["parent_id"] = parentID
		}
		return audit.Event{Action: "folder.create", TargetType: "folder", TargetID: strconv.FormatInt(folder.ID, 10), Detail: detail}, err
	})
	switch {
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, codeConflict, fmt.Sprintf("a folder named %q already exists here", name))
	case errors.Is(err, store.ErrInvalidReference):
		unknownFolder(w, parentID)
	case errors.Is(err, store.ErrFolderTooDeep):
		invalid(w, err.Error())
	case err != nil:
		s.internalError(w, r, err)
	default:
		writeJSON(w, http.StatusCreated, folderView(folder))
	}
}

// moveFolder moves a folder, with everything in it, inside another folder or to
// the top level. A folder's place decides who may run its jobs, so it is an
// administrator's call, like moving a job.
func (s *server) moveFolder(w http.ResponseWriter, r *http.Request) {
	if !isAdmin(r) {
		writeError(w, http.StatusForbidden, codeForbidden, "only an administrator may move a folder")
		return
	}
	id, ok := pathID(r)
	if !ok {
		notFound(w, "folder")
		return
	}
	var req struct {
		ParentID json.RawMessage `json:"parent_id"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	var parentID int64
	switch {
	case len(req.ParentID) == 0:
		invalid(w, "parent_id is required: a folder id, or null for the top level")
		return
	case string(req.ParentID) != "null":
		if err := json.Unmarshal(req.ParentID, &parentID); err != nil || parentID <= 0 {
			invalid(w, "parent_id must be a folder id, or null for the top level")
			return
		}
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		detail := map[string]any{"parent_id": nil}
		if parentID != 0 {
			detail["parent_id"] = parentID
		}
		return audit.Event{Action: "folder.move", TargetType: "folder", TargetID: strconv.FormatInt(id, 10), Detail: detail},
			store.MoveFolder(ctx, tx, id, parentID)
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "folder")
	case errors.Is(err, store.ErrInvalidReference):
		unknownFolder(w, parentID)
	case errors.Is(err, store.ErrFolderCycle), errors.Is(err, store.ErrFolderTooDeep):
		invalid(w, err.Error())
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, codeConflict, "a folder with that name already exists in the new place")
	case err != nil:
		s.internalError(w, r, err)
	default:
		folders, err := store.ListFolders(r.Context(), s.Pool)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		for _, f := range folders {
			if f.ID == id {
				writeJSON(w, http.StatusOK, folderView(f))
				return
			}
		}
		notFound(w, "folder")
	}
}
