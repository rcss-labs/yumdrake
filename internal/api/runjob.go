package api

import (
	"bytes"
	"context"
	"encoding/json"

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
	// RunNote is set when the plan has {run}: it is the number of the run the
	// step starts, which does not exist yet.
	RunNote string `json:"run_note,omitempty"`
}

// planChildren shapes the children's plans of a manifest for the viewer.
func planChildren(p auth.Principal, run store.Run, tree []engine.PlannedChild, m manifest.Manifest) []planChildView {
	out := []planChildView{}
	for _, child := range m.Children {
		view := planChildView{Step: child.Step}
		if planned, found := engine.ChildNamed(tree, child.Step); found && mayLookInto(p, run, planned.FolderID) {
			shown, noted := showRunPlaceholder(child.Manifest)
			plan := planOf(shown)
			plan.Children = planChildren(p, run, planned.Children, shown)
			view.Visible, view.Job, view.Plan = true, child.Job, &plan
			if noted {
				view.RunNote = "{run} is the number of the run this step starts; it is given when that run is created"
			}
		}
		out = append(out, view)
	}
	return out
}

// showRunPlaceholder writes {run} where the plan of a started job holds the
// token that stands for the number of the run it will be.
func showRunPlaceholder(m manifest.Manifest) (manifest.Manifest, bool) {
	raw, err := json.Marshal(m)
	if err != nil || !bytes.Contains(raw, []byte(engine.ChildRunToken)) {
		return m, false
	}
	raw = bytes.ReplaceAll(raw, []byte(engine.ChildRunToken), []byte("{run}"))
	var shown manifest.Manifest
	if err := json.Unmarshal(raw, &shown); err != nil {
		return m, false
	}
	return shown, true
}

// hiddenStartedLegs are the legs of the run's run-job steps whose started run the
// viewer may not look into: what names that run (the detail of a failure, the
// run number in the outputs) is not shown for them.
func (s *server) hiddenStartedLegs(ctx context.Context, p auth.Principal, run store.Run) (map[int64]bool, error) {
	children, err := store.ChildrenOfRun(ctx, s.Pool, run.ID)
	if err != nil || len(children) == 0 {
		return nil, err
	}
	legs, err := store.LegsOfRun(ctx, s.Pool, run.ID)
	if err != nil {
		return nil, err
	}
	steps, err := store.StepsOfRun(ctx, s.Pool, run.ID)
	if err != nil {
		return nil, err
	}
	nameOf := map[int64]string{}
	for _, st := range steps {
		nameOf[st.ID] = st.Name
	}
	stepOfLeg := map[int64]string{}
	for _, l := range legs {
		if l.StepID != nil {
			stepOfLeg[l.ID] = nameOf[*l.StepID]
		}
	}
	tree, err := engine.DecodeTree(run.Tree)
	if err != nil {
		return nil, err
	}
	hidden := map[int64]bool{}
	for _, child := range children {
		if child.StartedByLegID == nil {
			continue
		}
		planned, found := engine.ChildNamed(tree, stepOfLeg[*child.StartedByLegID])
		if !found || !mayLookInto(p, run, planned.FolderID) {
			hidden[*child.StartedByLegID] = true
		}
	}
	return hidden, nil
}

// hideStartedRuns removes from the run detail what names a started run the
// viewer may not look into.
func (s *server) hideStartedRuns(ctx context.Context, p auth.Principal, run store.Run, detail *runDetailView) error {
	hidden, err := s.hiddenStartedLegs(ctx, p, run)
	if err != nil || len(hidden) == 0 {
		return err
	}
	for i := range detail.Legs {
		if hidden[detail.Legs[i].ID] {
			detail.Legs[i].FailureDetail, detail.Legs[i].Outputs = "", nil
		}
	}
	for _, list := range [][]failureView{detail.Summary.Failures, detail.Summary.AllowedFailures} {
		for i := range list {
			if hidden[list[i].LegID] {
				list[i].Detail = ""
			}
		}
	}
	return nil
}
