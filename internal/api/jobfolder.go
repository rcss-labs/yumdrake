package api

import "github.com/rcss-labs/yumdrake/internal/auth"

// mayManageJobsIn reports whether the principal may manage jobs in the folder.
// A grant that is not limited to a folder (the only kind manage_jobs has today)
// covers every folder; folder 0 is only covered by such a grant.
func mayManageJobsIn(p auth.Principal, folderID int64) bool {
	return p.Can(auth.ManageJobs, auth.Target{FolderID: folderID})
}

// mayMoveJob is the rule for accepting a job's move to the folder its file
// names: manage_jobs on both the folder the job is pinned in and the target
// (for a target that does not exist yet, the deepest existing folder above it).
func mayMoveJob(p auth.Principal) func(fromFolderID, toFolderID int64) bool {
	return func(fromFolderID, toFolderID int64) bool {
		return mayManageJobsIn(p, fromFolderID) && mayManageJobsIn(p, toFolderID)
	}
}
