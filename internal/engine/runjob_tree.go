package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// treeApprovalOf says whether any job below the given children, at any depth,
// needs approval: the one rule creation and a re-run share, so a job two levels
// down cannot slip out of the approval of the run that starts it.
func treeApprovalOf(children []PlannedChild) bool {
	for _, member := range Descendants(children) {
		if member.ApprovalNeeds {
			return true
		}
	}
	return false
}

// TreeJob is one job of a run's tree (at any depth) with what it changes,
// worked out from what the run pinned: the job as it was, the selection and the
// inputs of its entry, and the run's inventory snapshot.
type TreeJob struct {
	PlannedChild
	Job     spec.Job
	Changes []spec.ForeignChange
}

// TreeJobs lists every job of the run's tree, parents before their children;
// nil for a run that starts none. Data that cannot be read is a pinnedDataError.
func TreeJobs(ctx context.Context, db store.DBTX, run store.Run) ([]TreeJob, error) {
	members, err := treeMembers(run)
	if err != nil || len(members) == 0 {
		return nil, err
	}
	snapshot, err := store.SnapshotByID(ctx, db, run.InventorySnapshotID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, &pinnedDataError{err}
	}
	if err != nil {
		return nil, err
	}
	var inv spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inv); err != nil {
		return nil, &pinnedDataError{fmt.Errorf("decode the inventory snapshot: %w", err)}
	}
	jobs := make([]TreeJob, 0, len(members))
	for _, member := range members {
		var job spec.Job
		if err := json.Unmarshal(member.JobSnapshot, &job); err != nil {
			return nil, &pinnedDataError{fmt.Errorf("decode the pinned job %q: %w", member.Job, err)}
		}
		changes, err := ForeignChangesOfWithInputs(job, inv, run.Environment, member.Selection, member.Inputs)
		if err != nil {
			return nil, &pinnedDataError{err}
		}
		jobs = append(jobs, TreeJob{PlannedChild: member, Job: job, Changes: changes})
	}
	return jobs, nil
}

// needsApproval says whether the job needs approval here: by its own label or
// because it changes a foreign account whose environments need it.
func (t TreeJob) needsApproval(label string) bool {
	return needsApproval(t.Job, label) || len(ForeignApprovalEnvironments(t.Job, t.Changes)) > 0
}

// treeApprovalRequired reports whether a job of the run's tree needs approval,
// worked out from what is pinned; unreadable data needs approval too.
func treeApprovalRequired(ctx context.Context, db store.DBTX, run store.Run) (bool, error) {
	jobs, err := TreeJobs(ctx, db, run)
	if err != nil {
		var unreadable *pinnedDataError
		if errors.As(err, &unreadable) {
			return true, nil
		}
		return false, err
	}
	for _, job := range jobs {
		if job.needsApproval(run.Label) {
			return true, nil
		}
	}
	return false, nil
}

// checkTreeApprover refuses p, naming the job, unless p may approve the foreign
// accounts that need approval for every job of the run's tree, for the folder
// each was pinned in.
func checkTreeApprover(ctx context.Context, db store.DBTX, p auth.Principal, run store.Run) error {
	jobs, err := TreeJobs(ctx, db, run)
	if err != nil {
		var unreadable *pinnedDataError
		if errors.As(err, &unreadable) {
			return &ForeignChangeError{Message: "could not work out which AWS accounts the jobs the run starts change: " + err.Error()}
		}
		return err
	}
	for _, job := range jobs {
		if missing, ok := MayApproveForeign(p, job.FolderID, job.Job, job.Changes); !ok {
			return &ForeignChangeError{Message: fmt.Sprintf("job %q, which step %q of this run starts, changes AWS accounts that need approval in %s, and you may not approve there", job.PlannedChild.Job, job.Step, missing)}
		}
	}
	return nil
}

// ApproverTreeReason says why p may not approve the run because of the jobs it
// starts ("" when p may): approve in the run's environment for each, and the
// foreign accounts of each. The API offers the approval only to those who may.
func ApproverTreeReason(ctx context.Context, db store.DBTX, p auth.Principal, run store.Run) string {
	if err := checkTreeAuthority(p, auth.Approve, run); err != nil {
		return err.Error()
	}
	if err := checkTreeApprover(ctx, db, p, run); err != nil {
		return err.Error()
	}
	return ""
}

// treeForeignRun refuses the requester, naming the job, unless it may still act
// (run, or restore) in every environment of every foreign account each job of
// the tree changes.
func treeForeignRun(jobs []TreeJob, p auth.Principal, action auth.Action) error {
	for _, job := range jobs {
		if err := checkForeignRun(p, action, job.FolderID, job.Changes); err != nil {
			return &ForeignChangeError{Message: fmt.Sprintf("job %q, which step %q of this run starts: %s", job.PlannedChild.Job, job.Step, err)}
		}
	}
	return nil
}

// treeForeignFreeze is the reason of the first freeze that holds an environment
// of a foreign account a job of the tree changes, "" when none does.
func treeForeignFreeze(run store.Run, jobs []TreeJob, active []store.Freeze) (reason, account string) {
	for _, job := range jobs {
		covered := run
		covered.JobID, covered.JobSourceID, covered.FolderID = job.PlannedChild.Job, job.JobSourceID, job.FolderID
		if why, acct := foreignFreeze(covered, job.Changes, active); why != "" {
			return fmt.Sprintf("%s (job %s, started by step %s)", why, job.PlannedChild.Job, job.Step), acct
		}
	}
	return "", ""
}

// TreeApprovalReasons words why each job of the run's tree that needs approval
// does, naming the job; empty when none does or the data cannot be read.
func TreeApprovalReasons(ctx context.Context, db store.DBTX, run store.Run) []string {
	jobs, err := TreeJobs(ctx, db, run)
	if err != nil {
		return nil
	}
	var reasons []string
	for _, job := range jobs {
		if needsApproval(job.Job, run.Label) {
			reasons = append(reasons, fmt.Sprintf("job %s, started by step %s, needs approval in label %s", job.PlannedChild.Job, job.Step, run.Label))
		}
		required := ForeignApprovalEnvironments(job.Job, job.Changes)
		for _, c := range job.Changes {
			if environments := required[c.Account]; len(environments) > 0 {
				reasons = append(reasons, fmt.Sprintf("job %s, started by step %s: %s", job.PlannedChild.Job, job.Step, ApprovalReason(c.Account, environments)))
			}
		}
	}
	return reasons
}
