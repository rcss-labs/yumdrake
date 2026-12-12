package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// The run-job step starts another job's run in the same environment and waits
// for it. One approval covers the whole tree of jobs only because the tree is
// planned and pinned when the root run is created (planTree): each child is
// stored as the job definition, folder, selection and inputs it had then, so
// the run that is created when the leg starts can only be what was approved,
// whatever happened to the job files or the active inventory since.

// PlannedChild is one run-job step's child as it was pinned when the run that
// holds the step was created, with the children of its own.
type PlannedChild struct {
	// Step is the run-job step of the parent that starts it, Job the child's job id.
	Step string `json:"step"`
	Job  string `json:"job"`
	// JobSourceID and FolderID say where the job lived: permissions are checked
	// against the folder as it was pinned, as the folder of a job is pinned.
	JobSourceID int64  `json:"job_source_id"`
	FolderID    int64  `json:"folder_id"`
	JobCommit   string `json:"job_commit"`
	// Job definition as read when the tree was planned.
	JobSnapshot json.RawMessage   `json:"job_snapshot"`
	Selection   Selection         `json:"selection"`
	Inputs      map[string]string `json:"inputs,omitempty"`
	// LockResources are the locks the child alone needs; the root run holds the
	// union of the whole tree, so the child run itself takes none.
	LockResources []string `json:"lock_resources,omitempty"`
	// ResourceServices names a service of this job for each lock, for the plan problems.
	ResourceServices map[string]string `json:"resource_services,omitempty"`
	ApprovalNeeds    bool              `json:"approval_needs,omitempty"`
	Children         []PlannedChild    `json:"children,omitempty"`
}

// ChildRunToken stands for the number of a started run in the plan of a job a
// run-job step starts: the number does not exist while the tree is pinned, so
// {run} is filled in with this text (valid wherever a number is) and the run's
// own number takes its place when the run is created. The parent's plan shows it
// as {run}.
const ChildRunToken = spec.ReservedRunToken

// DecodeTree reads the stored tree of a run.
func DecodeTree(raw []byte) ([]PlannedChild, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var tree []PlannedChild
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, fmt.Errorf("decode the tree of run-job steps: %w", err)
	}
	return tree, nil
}

func encodeTree(tree []PlannedChild) []byte {
	if len(tree) == 0 {
		return []byte("[]")
	}
	encoded, err := json.Marshal(tree)
	if err != nil { // plain structs cannot fail to encode
		panic(fmt.Sprintf("encode tree: %v", err))
	}
	return encoded
}

// ChildNamed finds the child a run-job step of the run starts.
func ChildNamed(tree []PlannedChild, step string) (PlannedChild, bool) {
	for _, child := range tree {
		if child.Step == step {
			return child, true
		}
	}
	return PlannedChild{}, false
}

// Descendants lists every job below the tree, parents before their children.
func Descendants(tree []PlannedChild) []PlannedChild {
	var all []PlannedChild
	for _, child := range tree {
		all = append(all, child)
		all = append(all, Descendants(child.Children)...)
	}
	return all
}

// TreeAuthorityError is ErrForbidden that names the job of the tree the person
// may not run or approve, and says which step starts it.
type TreeAuthorityError struct{ Message string }

func (e *TreeAuthorityError) Error() string { return e.Message }

func (e *TreeAuthorityError) Is(target error) bool { return target == ErrForbidden }

// runJobRuns says whether a run-job step makes its leg: its when, which can read
// only what the environment and the inputs decide, holds.
func runJobRuns(step spec.Step, environment spec.Environment, inputs map[string]string) (bool, error) {
	return step.RunsFor(spec.ServiceEnv{}, spec.PlaceholderValuesWithInputs(environment, "", nil, "", "", inputs))
}

// treePlan is what planning the jobs a job starts adds to its root run.
type treePlan struct {
	children []PlannedChild
	// resources and accounts are those of every job below, to merge into the root's.
	resources []string
	accounts  map[string]string
	// approval is true when some job below needs approval for the environment.
	approval bool
}

// planTree plans the jobs started by the run-job steps of job, recursively,
// for a run of job in env with the given selection and inputs. It checks what a
// run of each child needs exactly as creating it on its own would: the person
// may run it, its plan has no problems, its accounts are connected. Each refusal
// names the child job. path lists the jobs above, to refuse a cycle or a tree
// deeper than spec.MaxRunJobDepth even when the stored definitions allow it.
// planTree plans the jobs the job's run-job steps start. With requires, each
// child's own requires entries are checked as a run of the child would be,
// except for the steps named in skipRequires (a re-run leaves them out).
func (e *Engine) planTree(ctx context.Context, db store.DBTX, p auth.Principal, job spec.Job, path []string,
	inv spec.Inventory, env spec.Environment, sel Selection, inputs map[string]string, requires bool, skipRequires map[string]bool) (treePlan, error) {
	plan := treePlan{accounts: map[string]string{}}
	for _, step := range job.Steps {
		if step.Use != "run-job" {
			continue
		}
		runs, err := runJobRuns(step, env, inputs)
		if err != nil {
			return treePlan{}, fmt.Errorf("create run: step %q: %w: %w", step.Name, ErrNotRunnable, err)
		}
		if !runs {
			continue
		}
		child, sub, err := e.planChild(ctx, db, p, job, step, path, inv, env, sel, inputs, requires && !skipRequires[step.Name])
		if err != nil {
			return treePlan{}, err
		}
		plan.children = append(plan.children, child)
		plan.resources = append(plan.resources, child.LockResources...)
		plan.resources = append(plan.resources, sub.resources...)
		for account, why := range sub.accounts {
			plan.accounts[account] = why
		}
	}
	plan.approval = treeApprovalOf(plan.children)
	slices.Sort(plan.resources)
	plan.resources = slices.Compact(plan.resources)
	return plan, nil
}

func (e *Engine) planChild(ctx context.Context, db store.DBTX, p auth.Principal, job spec.Job, step spec.Step, path []string,
	inv spec.Inventory, env spec.Environment, sel Selection, inputs map[string]string, requires bool) (PlannedChild, treePlan, error) {
	notRunnable := func(format string, args ...any) (PlannedChild, treePlan, error) {
		return PlannedChild{}, treePlan{}, fmt.Errorf("create run: %w: step %q of job %q: "+format,
			append([]any{ErrNotRunnable, step.Name, job.ID}, args...)...)
	}
	if slices.Contains(path, step.Job) || step.Job == job.ID {
		return notRunnable("job %q would start itself", step.Job)
	}
	if len(path)+1 >= spec.MaxRunJobDepth+1 {
		return notRunnable("job %q is more than %d levels below the job that was started", step.Job, spec.MaxRunJobDepth)
	}
	source, err := store.GetJobSourceByJobID(ctx, db, step.Job)
	if errors.Is(err, store.ErrNotFound) {
		return notRunnable("job %q is not a job of this repository", step.Job)
	}
	if err != nil {
		return PlannedChild{}, treePlan{}, fmt.Errorf("create run: %w", err)
	}
	// Whoever may not run the child learns no more than that: the job's name is
	// what the step already wrote, and its content is not shown.
	target := auth.Target{Label: env.Label, Environment: env.Name, FolderID: source.FolderID}
	if !p.Can(auth.Run, target) {
		return PlannedChild{}, treePlan{}, fmt.Errorf("create run: %w", &TreeAuthorityError{Message: fmt.Sprintf(
			"you may not run job %q, which step %q of job %q starts: starting a job that starts it needs the run permission for every job it starts", step.Job, step.Name, job.ID)})
	}
	if !source.Runnable || len(source.LastGood) == 0 {
		return notRunnable("job %q has problems or was never read", step.Job)
	}
	var childJob spec.Job
	if err := json.Unmarshal(source.LastGood, &childJob); err != nil {
		return PlannedChild{}, treePlan{}, fmt.Errorf("create run: decode job %q: %w", step.Job, err)
	}
	if !slices.Contains(childJob.Labels, env.Label) {
		return notRunnable("job %q does not offer label %q, which environment %q has", step.Job, env.Label, env.Name)
	}
	values := spec.PlaceholderValuesWithInputs(env, "", nil, "", "", inputs)
	expanded, err := step.Expand(values)
	if err != nil {
		return notRunnable("%v", err)
	}
	parentVersions := make(map[string]string, len(sel))
	for id, choice := range sel {
		parentVersions[id] = choice.Version
	}
	versions, versionProblems := spec.RunJobChildVersions(expanded, job, childJob, parentVersions)
	if len(versionProblems) > 0 {
		return notRunnable("%s", strings.Join(versionProblems, "; "))
	}
	childInputs, inputProblems := childJob.CheckInputs(expanded.Inputs)
	if len(inputProblems) > 0 {
		return PlannedChild{}, treePlan{}, &InputsError{Problems: prefixed(childJob, fmt.Sprintf("job %q, started by step %q: ", step.Job, step.Name), inputProblems)}
	}
	childSel := Selection{}
	for _, group := range childJob.Groups {
		services := map[string]string{}
		for _, name := range group.Services {
			if _, inEnvironment := inv.Services[name].Environments[env.Name]; inEnvironment {
				services[name] = ""
			}
		}
		if len(services) > 0 {
			childSel[group.ID] = GroupSelection{Version: versions[group.ID], Services: services}
		}
	}
	built, problems := BuildWithInputs(childJob, inv, env.Name, childSel, childInputs)
	if len(problems) > 0 {
		for i := range problems {
			problems[i].Message = fmt.Sprintf("job %q, started by step %q: %s", step.Job, step.Name, problems[i].Message)
		}
		return PlannedChild{}, treePlan{}, &SelectionError{Problems: problems}
	}
	foreign, err := ForeignChangesOfWithInputs(childJob, inv, env.Name, childSel, childInputs)
	if err != nil {
		return notRunnable("%v", err)
	}
	if err := checkForeignRun(p, auth.Run, source.FolderID, foreign); err != nil {
		return PlannedChild{}, treePlan{}, fmt.Errorf("create run: %w", &TreeAuthorityError{Message: fmt.Sprintf("job %q, started by step %q: %s", step.Job, step.Name, err)})
	}
	if err := checkSlackConnected(ctx, db, childJob, built); err != nil {
		return PlannedChild{}, treePlan{}, fmt.Errorf("job %q, started by step %q: %w", step.Job, step.Name, err)
	}
	if err := checkWebhookSecret(ctx, db, childJob); err != nil {
		return PlannedChild{}, treePlan{}, fmt.Errorf("job %q, started by step %q: %w", step.Job, step.Name, err)
	}
	if err := checkCoralogixSecret(ctx, db, childJob); err != nil {
		return PlannedChild{}, treePlan{}, fmt.Errorf("job %q, started by step %q: %w", step.Job, step.Name, err)
	}
	if err := e.checkAccountsConnected(ctx, db, env, built.Legs, inv, built.Accounts); err != nil {
		return PlannedChild{}, treePlan{}, fmt.Errorf("job %q, started by step %q: %w", step.Job, step.Name, err)
	}
	if requires {
		// The child's own requires entries, for the services and versions it is planned with, as a run of
		// it would be checked; the refusal is the parent's and names the job and step that start it.
		_, refusal, err := e.checkRequires(ctx, db, childJob, env.Label, inv, builtTargets(built), e.now())
		if err != nil {
			return PlannedChild{}, treePlan{}, fmt.Errorf("create run: %w", err)
		}
		if refusal != nil {
			return PlannedChild{}, treePlan{}, prefixRequires(refusal, fmt.Sprintf("job %s (step %s): ", step.Job, step.Name))
		}
	}
	below, err := e.planTree(ctx, db, p, childJob, append(slices.Clone(path), job.ID), inv, env, childSel, childInputs, requires, nil)
	if err != nil {
		return PlannedChild{}, treePlan{}, err
	}
	if problems := orderingProblems(childJob, built, below.children); len(problems) > 0 {
		for i := range problems {
			problems[i].Message = fmt.Sprintf("job %q, started by step %q: %s", step.Job, step.Name, problems[i].Message)
		}
		return PlannedChild{}, treePlan{}, &SelectionError{Problems: problems}
	}
	child := PlannedChild{
		Step: step.Name, Job: step.Job, JobSourceID: source.ID, FolderID: source.FolderID, JobCommit: source.LastGoodCommit,
		JobSnapshot: source.LastGood, Selection: childSel, Inputs: childInputs, LockResources: built.Resources, ResourceServices: built.ResourceServices,
		ApprovalNeeds: needsApproval(childJob, env.Label) || len(ForeignApprovalEnvironments(childJob, foreign)) > 0,
		Children:      below.children,
	}
	for account, why := range built.Accounts {
		below.accounts[account] = why
	}
	return child, treePlan{resources: below.resources, accounts: below.accounts, approval: below.approval}, nil
}

func prefixed(job spec.Job, prefix string, problems []string) spec.Problems {
	list := make(spec.Problems, len(problems))
	for i, message := range problems {
		list[i] = spec.Problem{File: job.File, Message: prefix + message}
	}
	return list
}

// treeMembers lists the jobs of a run's tree with their pinned folder, for the
// permission checks at approval and start.
func treeMembers(run store.Run) ([]PlannedChild, error) {
	tree, err := DecodeTree(run.Tree)
	if err != nil {
		return nil, &pinnedDataError{err}
	}
	return Descendants(tree), nil
}

// checkTreeAuthority refuses p, naming the job, unless p has action (run, or
// approve) for every job in the run's tree, in the run's environment, for the
// folder each job was pinned in. Starting or approving a run is starting or
// approving everything it starts.
func checkTreeAuthority(p auth.Principal, action auth.Action, run store.Run) error {
	members, err := treeMembers(run)
	if err != nil {
		return &TreeAuthorityError{Message: "could not read which jobs the run starts: " + err.Error()}
	}
	verb := "run"
	if action == auth.Approve {
		verb = "approve"
	}
	for _, member := range members {
		target := auth.Target{Label: run.Label, Environment: run.Environment, FolderID: member.FolderID}
		if !p.Can(action, target) {
			return &TreeAuthorityError{Message: fmt.Sprintf("you may not %s job %q, which step %q of this run starts (a run and the jobs it starts are %s together)",
				verb, member.Job, member.Step, map[string]string{"run": "started", "approve": "approved"}[verb])}
		}
	}
	return nil
}

// dropSucceededRunJobs removes from a prepared re-run the run-job steps whose
// job the earlier run ran to success: their legs are marked succeeded (the earlier child is their run output) and their jobs
// leave the tree, so the new run neither starts them nor asks anyone to approve
// them again. (Locks merged for them stay: holding more than needed is safe.)
func dropSucceededRunJobs(pr prepared, succeeded map[string]int64) prepared {
	if len(succeeded) == 0 {
		return pr
	}
	kept := make([]PlannedChild, 0, len(pr.tree))
	for _, child := range pr.tree {
		if succeeded[child.Step] == 0 {
			kept = append(kept, child)
		}
	}
	pr.tree = kept
	pr.treeApproval = treeApprovalOf(kept)
	for i, step := range pr.built.Steps {
		if step.Use != "run-job" || succeeded[step.Name] == 0 {
			continue
		}
		for j := range pr.built.Legs {
			// The leg is already done: what needs it is not held back, and what reads
			// its outputs finds the earlier child.
			if l := &pr.built.Legs[j]; l.StepID != nil && *l.StepID == int64(i) {
				l.State = legSucceeded
				l.Outputs = map[string]string{"run": strconv.FormatInt(succeeded[step.Name], 10), "result": "succeeded"}
			}
		}
	}
	return pr
}
