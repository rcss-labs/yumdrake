package resolve

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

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
// A child's "{run}" is filled in with engine.ChildRunToken: the child's own
// number does not exist yet, and takes the token's place when it is created.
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
	// The log of this leg is read by whoever may see the run, who may not be allowed
	// to look into the job it starts: it gets one line, and the problems, not the
	// services, accounts and roles the plan of that job found. (The detail is in
	// the plan, which follows the visibility rule; the child's own log starts when
	// it is created.)
	env.Log("info", fmt.Sprintf("Planned job %s for step %s.", child.Job, child.Step))
	quiet := &quietEnv{Env: env}
	outer := env
	env = quiet
	defer func() {
		if n := quiet.problems.Load(); n > 0 {
			outer.Log("error", fmt.Sprintf("job %s for step %s could not be planned: %d problems", child.Job, child.Step, n))
		}
	}()
	childRun := run
	childRun.JobID, childRun.JobCommit, childRun.JobSnapshot, childRun.FolderID = job.ID, child.JobCommit, child.JobSnapshot, child.FolderID
	r := &resolution{
		x: x, env: env, run: childRun, inputs: child.Inputs, artifactPrefix: scope, childRunToken: engine.ChildRunToken, inventory: inv,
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
	// So is a freeze on an environment of an account the job changes besides the run's.
	changes, err := engine.ForeignChangesOfWithInputs(job, inv, run.Environment, child.Selection, child.Inputs)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("could not work out the accounts the job changes: %w", err)
	}
	for _, change := range changes {
		for _, foreign := range change.Environments {
			frozenRun := childRun
			frozenRun.Environment = foreign.Name
			if reason := store.FrozenReason(frozenRun, active); reason != "" {
				detail := fmt.Sprintf("%s (environment %s, account %s)", reason, foreign.Name, change.Account)
				env.Log("error", "Frozen: "+detail)
				m.Checks = append(m.Checks, manifest.Check{Name: "Frozen", Status: "failed", Detail: detail})
			}
		}
	}
	if m.Children, err = x.resolveChildren(ctx, env, run, active, child.Children, scope); err != nil {
		return manifest.Manifest{}, err
	}
	m.ID = manifest.Identity(m)
	return m, nil
}

// quietEnv keeps the log of a job's plan out of the log of the run that starts
// the job: what that plan found (services, accounts, locations) is shown only in
// its plan, which follows the visibility rule of the started job. Problems are
// only counted.
type quietEnv struct {
	runner.Env
	problems atomic.Int32
}

func (q *quietEnv) Log(level, text string) {
	if level == "error" {
		q.problems.Add(1)
	}
}
