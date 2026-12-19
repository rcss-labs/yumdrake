// Package fake holds step executors that change nothing real. They exist for
// development and tests: a person can try every outcome from the UI by the
// version they pick, and tests drive them with Options. The runner registers
// them only when YUMDRAKE_ENV=dev and YUMDRAKE_FAKE_STEPS=true.
//
// The version string selects the outcome of the ecs-deploy fake: containing
// "fail" it fails with "health checks failed", containing "unknown" it ends
// unknown, containing "slow" it takes Options.SlowFor, containing "wait" it makes
// the change (taking Options.StepTime) and then waits Options.SlowFor, as
// ecs-deploy waits for the service to be stable, so a runner can be stopped in
// the wait. The words apply to every step of a leg with that version, not only
// ecs-deploy. Otherwise it succeeds after Options.StepTime.
package fake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Options tune the fakes.
type Options struct {
	// StepTime is how long a normal fake step takes. SlowFor is how long a
	// version containing "slow" takes.
	StepTime, SlowFor time.Duration
	// World is the pretend external system. Nil means each Register creates a
	// private one.
	World *World
}

// World is a concurrency-safe stand-in for the external system. It records
// each applied change by operation key with a count, so a test can prove a
// change happened exactly once and a fake that sees runner.ErrAmbiguous can
// check whether the change is already in place.
type World struct {
	mu      sync.Mutex
	applied map[string]int
	dir     string
}

// NewWorld returns an empty world.
func NewWorld() *World { return &World{applied: map[string]int{}} }

// NewFileWorld returns a world kept in dir (created if missing), shared by every
// process that opens the same directory: each Apply appends one line to the
// file applied.log there, and Count and Keys read the file. The high
// availability test gives it to every runner process, so the runner that takes a
// leg over sees what the killed one changed and the test can count each change.
// It returns an error when dir is empty, not absolute or cannot be created.
func NewFileWorld(dir string) (*World, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("fake: world directory %q must be an absolute path", dir)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("fake: create world directory: %w", err)
	}
	return &World{applied: map[string]int{}, dir: dir}, nil
}

// worldLog is the file a file world keeps its applied changes in.
func (w *World) worldLog() string { return filepath.Join(w.dir, "applied.log") }

// Apply records one application of the change named key. A file world that
// cannot record it panics: a silent loss would make a test pass wrongly.
func (w *World) Apply(key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dir == "" {
		w.applied[key]++
		return
	}
	f, err := os.OpenFile(w.worldLog(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(fmt.Sprintf("fake: open world log: %v", err))
	}
	if _, err := f.Write([]byte(key + "\n")); err != nil {
		_ = f.Close()
		panic(fmt.Sprintf("fake: write world log: %v", err))
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		panic(fmt.Sprintf("fake: sync world log: %v", err))
	}
	if err := f.Close(); err != nil {
		panic(fmt.Sprintf("fake: close world log: %v", err))
	}
}

// logLines returns the complete lines of a file world's log; the caller holds mu.
func (w *World) logLines() []string {
	b, err := os.ReadFile(w.worldLog())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		panic(fmt.Sprintf("fake: read world log: %v", err))
	}
	lines := strings.Split(string(b), "\n")
	// The last element is empty when the file ends in a newline, or a partial line being written: drop it either way.
	return lines[:len(lines)-1]
}

// Count is how many times the change named key was applied.
func (w *World) Count(key string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dir == "" {
		return w.applied[key]
	}
	n := 0
	for _, line := range w.logLines() {
		if line == key {
			n++
		}
	}
	return n
}

// Keys lists the applied changes, sorted.
func (w *World) Keys() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	keys := make([]string, 0)
	if w.dir == "" {
		for k := range w.applied {
			keys = append(keys, k)
		}
	} else {
		seen := map[string]bool{}
		for _, line := range w.logLines() {
			if !seen[line] {
				seen[line] = true
				keys = append(keys, line)
			}
		}
	}
	sort.Strings(keys)
	return keys
}

// Registrar is what Register needs; *runner.Runner satisfies it.
type Registrar interface {
	Register(kind string, e runner.Executor)
}

// Register adds the fakes for resolve, revalidate and every step action.
func Register(r Registrar, opts Options) {
	f := newFakes(opts)
	r.Register("resolve", runner.Executor(executorFunc(f.resolve)))
	r.Register("revalidate", runner.Executor(executorFunc(f.revalidate)))
	deploySteps(r, f)
}

// RegisterDeploySteps adds only the fakes for the step actions, so the real
// resolve and revalidate stay in place.
func RegisterDeploySteps(r Registrar, opts Options) {
	deploySteps(r, newFakes(opts))
}

func newFakes(opts Options) *fakes {
	if opts.World == nil {
		opts.World = NewWorld()
	}
	return &fakes{opts: opts}
}

func deploySteps(r Registrar, f *fakes) {
	r.Register("copy-config", runner.Executor(executorFunc(f.copyConfig)))
	r.Register("ecs-deploy", withFakeOutputs("ecs-deploy", executorFunc(f.ecsDeploy)))
	for _, action := range []struct{ use, doing, done string }{
		{"ecs-restart", "forcing a new deployment of the same task definition", "service is stable after the restart"},
		{"verify", "checking the health of the service", "service has been healthy for the whole window"},
		{"ecs-shutdown", "recording the task count and scaling the service to zero", "service is shut down"},
		{"ecs-resume", "putting the recorded task count back", "service is running again"},
		{"s3-action", "copying S3 objects", "the S3 objects are copied"},
		{"ecr-promote", "pretending to copy the image into the service's repository", "the image is in the service's repository"},
		{"git-checkout", "pretending to check out the repository", "the repository is in the workspace"},
		{"run-code", "running the build in a pretend one-off task", "the code exited with status 0"},
		{"terragrunt-plan", "pretending to plan the Terragrunt units", "the pretend plan is made"},
		{"terragrunt-apply", "pretending to plan and apply the Terragrunt units", "the pretend plan is applied"},
		{"helm-diff", "pretending to diff the Helm release", "the pretend diff is made"},
		{"helm-upgrade", "pretending to diff and upgrade the Helm release", "the pretend release is upgraded"},
		{"helm-rollback", "pretending to roll the Helm release back", "the pretend release is rolled back"},
		{"k8s-job", "pretending to run the Kubernetes Job", "the pretend Job completed"},
		{"k8s-restart", "pretending to restart the Kubernetes workload", "the pretend workload is rolled out"},
		{"k8s-scale", "pretending to scale the Kubernetes workload", "the pretend workload has the wanted size"},
		{"k8s-shutdown", "pretending to shut the Kubernetes workloads down", "the pretend workloads are shut down"},
		{"k8s-resume", "pretending to put the Kubernetes workloads back", "the pretend workloads are running again"},
		{"k8s-wait", "pretending to wait for the Kubernetes workloads", "the pretend workloads are ready"},
		{"k8s-apply", "pretending to apply the Kubernetes manifests", "the pretend manifests are applied"},
		{"k8s-cronjob", "pretending to change the Kubernetes CronJob", "the pretend CronJob is in the wanted state"},
		{"helm-uninstall", "pretending to uninstall the Helm release", "the pretend release is uninstalled"},
		{"s3-publish", "publishing the folder to the pretend site bucket", "the site is published"},
		{"restore-publish", "putting the previous site back in the pretend site bucket", "the previous site is back"},
		{"cf-invalidation", "asking the pretend distribution to invalidate its paths", "the invalidation is complete"},
		{"cf-origin", "pointing a behaviour of the pretend distribution at another origin", "the pretend distribution is deployed"},
		{"restore-cf-origin", "pointing the pretend behaviour back at its previous origin", "the pretend behaviour is back"},
		{"route53-record", "shifting the pretend record's weights or alias target", "the pretend record is in sync"},
		{"restore-route53-record", "putting the pretend record back", "the pretend record is back"},
		{"ec2-action", "starting, stopping or rebooting the pretend instances", "the pretend instances are in the wanted state"},
		{"rds-action", "stopping, starting, rebooting or taking a snapshot of the pretend databases", "the pretend databases are in the wanted state"},
		{"ssm-command", "running the command on the pretend instances", "every pretend instance ran the command"},
		{"asg-action", "stopping, starting, resizing or refreshing the pretend groups", "the pretend groups are in the wanted state"},
		{"eks-nodegroup", "updating the version or sizes of the pretend node group", "the pretend node group is in the wanted state"},
		{"eks-addon", "updating the pretend add-on", "the pretend add-on is at the wanted version"},
		{"events-rule", "switching the pretend rules off or on", "the pretend rules are in the wanted state"},
		{"ecs-scale", "setting the pretend service's size", "the pretend service has the wanted size"},
		{"ecs-run-task", "running the pretend service's code once", "the pretend task exited with 0"},
		{"log-check", "watching the pretend service's log", "the pretend log stayed quiet for the whole watch"},
		{"lambda-deploy", "updating the code of the pretend function", "the pretend function runs the new code"},
		{"lambda-invoke", "calling the pretend function", "the pretend function answered"},
		{"http-request", "sending the pretend request", "the pretend server answered with the expected status"},
		{"github-workflow", "starting the pretend workflow and waiting for its run", "the pretend workflow run succeeded"},
		{"terraducktel-apply", "pretending to plan, approve and apply the workspace", "the pretend workspace is applied"},
		{"terraducktel-plan", "pretending to plan the workspace", "the pretend plan is ready"},
		{"terraducktel-drift", "pretending to read the drift report of the workspace", "the pretend workspace has not drifted"},
		{"snyk-check", "pretending to read Snyk's findings of the image", "the pretend image passed the Snyk gate"},
		{"restore-lambda", "pointing the pretend function's alias back", "the pretend alias is back"},
		{"lambda-alias", "pointing the pretend function's alias at a version", "the pretend alias points at the version"},
		{"lambda-shift", "shifting the pretend alias's traffic step by step", "the pretend alias sends all traffic to the new version"},
		{"lambda-check", "reading the pretend function's metrics", "the pretend function's metrics are within bounds"},
	} {
		r.Register(action.use, withFakeOutputs(action.use, executorFunc(f.versionless(action.use, action.doing, action.done))))
	}
}

// fakeOutputs are the values a pretend step gives for each fixed output of its
// action, so that a job reading {steps.x.y} runs with the fake runner.
var fakeOutputs = map[string]string{
	"version": "1", "update_id": "pretend-update-1", "code_sha256": "ZmFrZS1jb2RlLXNoYTI1Ng==", "status": "200", "result": `{"ok":true}`,
	"task_id": "0f4ke7a5k1d", "exit_code": "0", "task_definition": "pretend:1",
	"image_digest": "sha256:0000000000000000000000000000000000000000000000000000000000000000",
	"image_uri":    "000000000000.dkr.ecr.eu-west-1.amazonaws.com/pretend@sha256:0000000000000000000000000000000000000000000000000000000000000000",
	"image_uris":   `{"eu-west-1":"000000000000.dkr.ecr.eu-west-1.amazonaws.com/pretend@sha256:0000000000000000000000000000000000000000000000000000000000000000"}`,
	"location":     "s3://pretend-bucket/site/", "snapshot": "yumdrake-1-pretend-db", "commit": "0123456789abcdef0123456789abcdef01234567",
	"run_url": "https://example.invalid/pretend/actions/runs/1", "conclusion": "success",
	"run_id": "pretend-run-1", "workspace_id": "pretend-workspace-1", "add": "0", "change": "0", "destroy": "0",
	"digest": "sha256:0000000000000000000000000000000000000000000000000000000000000000", "verdict": "pass",
	"revision": "1", "changed": "false",
	"drifted": "false", "detected_at": "2026-01-01T00:00:00Z",
	"versions": `{"pretend-function":"1"}`, "previous": "0",
	"invocations": "1", "errors": "0", "error_rate": "0", "throttles": "0", "p99_ms": "1", "iterator_age_ms": "0",
}

// withFakeOutputs gives a succeeded pretend step the outputs of its action.
func withFakeOutputs(use string, inner runner.Executor) runner.Executor {
	return executorFunc(func(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
		out := inner.Execute(ctx, env, task)
		do := ""
		if task.Step != nil {
			if plan, ok := manifest.StepPlanOf(task.Run.Manifest, task.Leg.Service, task.Step.Name); ok {
				do = plan.Do
			}
		}
		if names := spec.FixedOutputs(use, do); out.State == "succeeded" && len(names) > 0 {
			out.Outputs = make(map[string]string, len(names))
			for _, name := range names {
				out.Outputs[name] = fakeOutputs[name]
			}
		}
		return out
	})
}

// selector is the word that picks a fake step's outcome (fail, unknown, slow):
// the leg's version when it has one, otherwise the service name, because the
// actions that need no version have none.
func selector(task queue.Claimed) string {
	if task.Leg.Version != "" {
		return task.Leg.Version
	}
	return task.Leg.Service
}

// versionless is the fake of an action that needs no version.
func (f *fakes) versionless(use, doing, done string) func(context.Context, runner.Env, queue.Claimed) queue.Outcome {
	return func(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
		word := selector(task)
		if strings.Contains(word, "fail") {
			env.Log("info", fmt.Sprintf("%s: %s", use, task.Leg.Service))
			if !pause(ctx, f.opts.StepTime) {
				return stopped(env, ctx)
			}
			env.Log("error", "the service did not reach the state this step waits for")
			return queue.Outcome{State: "failed", FailureShort: "service did not reach the expected state", FailureDetail: "the fake service was told to fail"}
		}
		if strings.Contains(word, "unknown") {
			env.Log("info", fmt.Sprintf("%s: %s", use, task.Leg.Service))
			env.Log("warn", "lost contact with the cluster; the outcome is not known")
			return queue.Outcome{State: "unknown", FailureShort: "outcome unknown", FailureDetail: "lost contact with the cluster"}
		}
		return f.change(ctx, env, task, use, doing, done)
	}
}

type executorFunc func(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome

func (f executorFunc) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	return f(ctx, env, task)
}

type fakes struct{ opts Options }

// pause waits d or until ctx ends; false means ctx ended first.
func pause(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func stopped(env runner.Env, ctx context.Context) queue.Outcome {
	if env.CancelRequested(context.WithoutCancel(ctx)) {
		return queue.Outcome{State: "cancelled", FailureShort: "cancelled on request"}
	}
	return queue.Outcome{State: "unknown", FailureShort: "runner stopped", FailureDetail: "the fake step was interrupted"}
}

// selectionEntry mirrors engine.GroupSelection's JSON (no field tags).
// ConfigBranch is deliberately not read: the fake plan has no env config items to show a branch on.
type selectionEntry struct {
	Version  string
	Services map[string]string
}

func (f *fakes) resolve(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	env.Log("info", "resolving the selection against the inventory snapshot")
	var selection map[string]selectionEntry
	if len(task.Run.Selection) > 0 {
		if err := json.Unmarshal(task.Run.Selection, &selection); err != nil {
			return queue.Outcome{State: "failed", FailureShort: "selection is not valid", FailureDetail: err.Error()}
		}
	}
	groups := make([]string, 0, len(selection))
	for g := range selection {
		groups = append(groups, g)
	}
	sort.Strings(groups)
	services := []manifest.Service{}
	for _, g := range groups {
		names := make([]string, 0, len(selection[g].Services))
		for s := range selection[g].Services {
			names = append(names, s)
		}
		sort.Strings(names)
		for _, s := range names {
			version := selection[g].Services[s]
			if version == "" {
				version = selection[g].Version
			}
			// A previous task definition gives the service page a restore source.
			services = append(services, manifest.Service{Name: s, Group: g, Version: version, Config: []manifest.ConfigItem{},
				PreviousTaskDefinition: fmt.Sprintf("arn:aws:ecs:fake:000000000000:task-definition/%s:1", s)})
			env.Log("info", strings.TrimSpace(fmt.Sprintf("selected %s %s", s, version))+" in group "+g)
		}
	}
	if !pause(ctx, f.opts.StepTime) {
		return stopped(env, ctx)
	}
	// A real manifest of this run: the engine refuses a plan that is not.
	plan := manifest.Manifest{
		RunID: task.Run.ID, Environment: task.Run.Environment, Label: task.Run.Label, AWSAccount: task.Run.AWSAccount,
		InventoryCommit: task.Run.InventoryCommit, JobCommit: task.Run.JobCommit, Services: services, Checks: []manifest.Check{},
	}
	plan.ID = manifest.Identity(plan)
	encoded, err := json.Marshal(plan)
	if err != nil {
		return queue.Outcome{State: "failed", FailureShort: "could not build the manifest", FailureDetail: err.Error()}
	}
	env.Log("ok", fmt.Sprintf("resolved %d services", len(services)))
	return queue.Outcome{State: "succeeded", Result: encoded}
}

func (f *fakes) revalidate(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	env.Log("info", "checking that the plan still matches "+task.Run.Environment)
	if !pause(ctx, f.opts.StepTime) {
		return stopped(env, ctx)
	}
	if strings.Contains(task.Run.Environment, "stale") {
		env.Log("error", "the environment changed since the plan was made")
		return queue.Outcome{State: "failed", FailureShort: "plan is stale", FailureDetail: "environment " + task.Run.Environment + " changed since the plan was made"}
	}
	env.Log("ok", "plan is still valid")
	return queue.Outcome{State: "succeeded", Result: []byte(`{}`)}
}

func (f *fakes) copyConfig(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	return f.change(ctx, env, task, "copy-config", "copying configuration", "configuration copied")
}

func (f *fakes) ecsDeploy(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	version := task.Leg.Version
	if strings.Contains(version, "fail") {
		env.Log("info", fmt.Sprintf("deploying %s %s", task.Leg.Service, version))
		if !pause(ctx, f.opts.StepTime) {
			return stopped(env, ctx)
		}
		env.Log("error", "tasks started but the target group reports unhealthy")
		return queue.Outcome{State: "failed", FailureShort: "health checks failed", FailureDetail: "the new tasks did not become healthy"}
	}
	if strings.Contains(version, "unknown") {
		env.Log("info", fmt.Sprintf("deploying %s %s", task.Leg.Service, version))
		env.Log("warn", "lost contact with the cluster; the outcome is not known")
		return queue.Outcome{State: "unknown", FailureShort: "outcome unknown", FailureDetail: "lost contact with the cluster"}
	}
	return f.change(ctx, env, task, "ecs-deploy", "registering task definition and updating the service", "service is stable")
}

// change is the shared shape of the real steps: log, make one pretend change
// through Env.Do, reconcile when an earlier attempt left it ambiguous.
func (f *fakes) change(ctx context.Context, env runner.Env, task queue.Claimed, use, doing, done string) queue.Outcome {
	key := fmt.Sprintf("%s/%s/%s", use, task.Leg.Service, task.Leg.Version)
	word := selector(task)
	duration := f.opts.StepTime
	settle := strings.Contains(word, "wait")
	if !settle && strings.Contains(word, "slow") {
		duration = f.opts.SlowFor
	}
	env.Log("info", fmt.Sprintf("%s: %s %s", use, task.Leg.Service, task.Leg.Version))
	env.Log("info", doing)
	_, err := env.Do(ctx, use, key, map[string]string{"service": task.Leg.Service, "version": task.Leg.Version}, func() (any, error) {
		if !pause(ctx, duration) {
			return nil, ctx.Err()
		}
		f.opts.World.Apply(key)
		return map[string]string{"applied": key}, nil
	})
	switch {
	case err == nil:
	case errors.Is(err, runner.ErrAmbiguous):
		env.Log("warn", "an earlier attempt may have made this change; checking the system")
		if f.opts.World.Count(key) == 0 {
			return queue.Outcome{State: "unknown", FailureShort: "change not in place", FailureDetail: "the earlier attempt's change is not visible in the system"}
		}
		env.Log("info", "the change is already in place")
	case errors.Is(err, runner.ErrMaybeApplied):
		// The change may be in place although nothing recorded it: unknown, not
		// failed, so the run keeps its locks until a person reconciles.
		env.Log("warn", "the change may have been applied but could not be recorded")
		return queue.Outcome{State: "unknown", FailureShort: "outcome unknown", FailureDetail: err.Error()}
	case ctx.Err() != nil:
		return stopped(env, ctx)
	default:
		env.Log("error", err.Error())
		return queue.Outcome{State: "failed", FailureShort: "change failed", FailureDetail: err.Error()}
	}
	if settle {
		env.Log("info", "waiting for the pretend service to settle")
		if !pause(ctx, f.opts.SlowFor) {
			return stopped(env, ctx)
		}
	}
	env.Log("ok", done)
	return queue.Outcome{State: "succeeded", Result: []byte(`{}`)}
}
