package api

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestMovingAJobNeedsManageJobsOnBothFolders(t *testing.T) {
	const from, to = 10, 20
	onlyFrom := auth.Principal{Grants: []store.Grant{{Action: "manage_jobs", FolderID: from}}}
	onlyTo := auth.Principal{Grants: []store.Grant{{Action: "manage_jobs", FolderID: to}}}
	both := auth.Principal{Grants: []store.Grant{{Action: "manage_jobs", FolderID: from}, {Action: "manage_jobs", FolderID: to}}}
	global := auth.Principal{Grants: []store.Grant{{Action: "manage_jobs"}}}
	runOnly := auth.Principal{Grants: []store.Grant{{Action: "run", FolderID: to}}}
	for _, tc := range []struct {
		name string
		p    auth.Principal
		to   int64
		want bool
	}{
		{"only the current folder", onlyFrom, to, false},
		{"only the folder the file names", onlyTo, to, false},
		{"both folders", both, to, true},
		{"an unscoped grant covers both", global, to, true},
		{"an unscoped grant covers a folder that does not exist yet", global, 0, true},
		{"folder-scoped grants never cover a new top-level folder", both, 0, false},
		{"a run grant is not manage_jobs", runOnly, to, false},
		{"an administrator", auth.Principal{Admin: true}, 0, true},
	} {
		if got := mayMoveJob(tc.p)(from, tc.to); got != tc.want {
			t.Errorf("%s: mayMoveJob = %v, want %v", tc.name, got, tc.want)
		}
	}
}
