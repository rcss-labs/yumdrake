package api

import (
	"context"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// startedRunView is a run a run-job step started. Someone who may see the
// parent but may not look into the started job (view_logs on the job's folder
// and the environment's label) is told only that a run was started by the step:
// Visible is false and no number, job, state or plan is given.
type startedRunView struct {
	Step    string `json:"step"`
	Visible bool   `json:"visible"`
	Run     int64  `json:"run,omitempty"`
	JobID   string `json:"job_id,omitempty"`
	JobName string `json:"job_name,omitempty"`
	State   string `json:"state,omitempty"`
}

// mayLookInto says whether p may see the content of a job a run started: the
// same permission that gates its logs, on the job's folder as it was pinned.
func mayLookInto(p auth.Principal, run store.Run, folderID int64) bool {
	return p.Can(auth.ViewLogs, auth.Target{Label: run.Label, Environment: run.Environment, FolderID: folderID})
}

// startedRuns lists the runs the run's run-job steps started, in step order, and
// the steps whose run is not started yet.
func (s *server) startedRuns(ctx context.Context, p auth.Principal, run store.Run) ([]startedRunView, error) {
	out := []startedRunView{}
	children, err := store.ChildrenOfRun(ctx, s.Pool, run.ID)
	if err != nil || len(children) == 0 {
		return out, err
	}
	legs, err := store.LegsOfRun(ctx, s.Pool, run.ID)
	if err != nil {
		return nil, err
	}
	steps, err := store.StepsOfRun(ctx, s.Pool, run.ID)
	if err != nil {
		return nil, err
	}
	stepOfLeg := map[int64]string{}
	names := map[int64]string{}
	for _, st := range steps {
		names[st.ID] = st.Name
	}
	for _, l := range legs {
		if l.StepID != nil {
			stepOfLeg[l.ID] = names[*l.StepID]
		}
	}
	tree, err := engine.DecodeTree(run.Tree)
	if err != nil {
		return nil, err
	}
	for _, child := range children {
		step := ""
		if child.StartedByLegID != nil {
			step = stepOfLeg[*child.StartedByLegID]
		}
		view := startedRunView{Step: step}
		if planned, found := engine.ChildNamed(tree, step); found && mayLookInto(p, run, planned.FolderID) {
			view.Visible = true
			view.Run, view.JobID, view.State = child.ID, child.JobID, child.State
			if named, err := store.NamesOfRuns(ctx, s.Pool, []int64{child.ID}); err == nil {
				view.JobName = named[child.ID].JobName
			}
		}
		out = append(out, view)
	}
	return out, nil
}

// planChildView is the plan of a job a run-job step starts, shown under the
// step; a viewer who may not look into the job gets Visible false and nothing else.
type planChildView struct {
	Step    string    `json:"step"`
	Visible bool      `json:"visible"`
	Job     string    `json:"job,omitempty"`
	Plan    *planView `json:"plan,omitempty"`
}

// planChildren shapes the children's plans of a manifest for the viewer.
func planChildren(p auth.Principal, run store.Run, tree []engine.PlannedChild, m manifest.Manifest) []planChildView {
	out := []planChildView{}
	for _, child := range m.Children {
		view := planChildView{Step: child.Step}
		if planned, found := engine.ChildNamed(tree, child.Step); found && mayLookInto(p, run, planned.FolderID) {
			plan := planOf(child.Manifest)
			plan.Children = planChildren(p, run, planned.Children, child.Manifest)
			view.Visible, view.Job, view.Plan = true, child.Job, &plan
		}
		out = append(out, view)
	}
	return out
}
