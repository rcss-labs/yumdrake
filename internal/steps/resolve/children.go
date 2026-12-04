package resolve

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// resolveChildren plans the jobs the run's run-job steps start, from the tree
// the run pinned when it was created: each child is resolved exactly as a run
// of its job would be, against the same inventory snapshot, so the run's one
// approval is an approval of everything that will happen. The children's copies
// of files are stored under a prefix of their own, so a service that two jobs
// both deploy does not overwrite the other's copy.
//
// A child's "{run}" is the number of the run that holds the tree: the child's
// own number does not exist yet.
func (x *executor) resolveChildren(ctx context.Context, env runner.Env, run store.Run, active []store.Freeze, tree []engine.PlannedChild, prefix string) ([]manifest.ChildPlan, error) {
	plans := make([]manifest.ChildPlan, 0, len(tree))
	for i, child := range tree {
		scope := prefix + "child-" + strconv.Itoa(i+1) + "-"
		plan, err := x.resolveChild(ctx, env, run, active, child, scope)
		if err != nil {
			return nil, fmt.Errorf("job %s: %w", child.Job, err)
		}
		plans = append(plans, manifest.ChildPlan{Step: child.Step, Job: child.Job, Manifest: plan})
	}
	return plans, nil
}

func (x *executor) resolveChild(ctx context.Context, env runner.Env, run store.Run, active []store.Freeze, child engine.PlannedChild, scope string) (manifest.Manifest, error) {
	var job spec.Job
	if err := json.Unmarshal(child.JobSnapshot, &job); err != nil {
		return manifest.Manifest{}, fmt.Errorf("could not read the pinned job: %w", err)
	}
	inv, err := x.d.Inventory(ctx, run.InventorySnapshotID)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("could not read inventory snapshot %d: %w", run.InventorySnapshotID, err)
	}
	selection, err := json.Marshal(child.Selection)
	if err != nil {
		return manifest.Manifest{}, err
	}
	environment := spec.Environment{Name: run.Environment, Label: run.Label, AWSAccount: run.AWSAccount}
	targets, err := targetsOf(selection, job, inv, environment, child.Inputs)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("the pinned selection does not match the inventory snapshot: %w", err)
	}
	env.Log("info", fmt.Sprintf("Resolving %d services of job %s, started by step %s.", len(targets), child.Job, child.Step))
	childRun := run
	childRun.JobID, childRun.JobCommit, childRun.JobSnapshot, childRun.FolderID = job.ID, child.JobCommit, child.JobSnapshot, child.FolderID
	r := &resolution{
		x: x, env: env, run: childRun, inputs: child.Inputs, artifactPrefix: scope,
		session: fmt.Sprintf("yumdrake-runner-run-%d", run.ID),
		clients: map[string]*clientsEntry{}, sources: map[string]*sourceEntry{},
	}
	if found, ok := inv.Environment(run.Environment); ok {
		r.configFallback = found.UsesConfigFallback()
	}
	results := make([]serviceResult, len(targets))
	slots := make(chan struct{}, x.d.Parallel)
	var wg sync.WaitGroup
	for i := range targets {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			results[i] = r.resolveService(ctx, targets[i])
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return manifest.Manifest{}, ctx.Err()
	}
	m := manifest.Manifest{
		RunID: run.ID, Environment: run.Environment, Label: run.Label, AWSAccount: run.AWSAccount,
		InventoryCommit: run.InventoryCommit, JobCommit: child.JobCommit,
		Services: make([]manifest.Service, 0, len(results)), Checks: []manifest.Check{},
	}
	for _, res := range results {
		m.Services = append(m.Services, res.service)
		m.Checks = append(m.Checks, res.checks...)
	}
	// A freeze of the child's job (or of the whole environment) holds the tree.
	if reason := store.FrozenReason(childRun, active); reason != "" {
		env.Log("error", "Frozen: "+reason)
		m.Checks = append(m.Checks, manifest.Check{Name: "Frozen", Status: "failed", Detail: reason})
	}
	if m.Children, err = x.resolveChildren(ctx, env, run, active, child.Children, scope); err != nil {
		return manifest.Manifest{}, err
	}
	m.ID = manifest.Identity(m)
	return m, nil
}
