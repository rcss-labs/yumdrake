package api

import (
	"net/http"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// folderResponse is one folder of the tree. Folders are made by job syncs from
// the `folder:` of each job file; the API only lists them.
type folderResponse struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// ParentID is the folder this one sits in; null for a top-level folder.
	ParentID *int64 `json:"parent_id"`
	// Path is the names from the top-level folder down to this folder, itself included.
	Path []string `json:"path"`
	// JobCountTotal counts the jobs in this folder and in every folder below it,
	// so a client can hide folders that hold none.
	JobCountTotal int `json:"job_count_total"`
}

func folderView(f store.Folder) folderResponse {
	out := folderResponse{ID: f.ID, Name: f.Name, Path: f.Path, JobCountTotal: f.JobCountTotal}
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
