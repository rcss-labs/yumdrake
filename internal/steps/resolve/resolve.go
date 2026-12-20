// Package resolve is the "resolve" executor: it turns a planned run into a
// pinned manifest and runs the preflight checks, reading ECS, ECR, GitHub and
// S3 and storing copies of the config files in the artifact bucket. It makes
// no change to any environment, so it needs no Env.Do: a rerun reads the same
// inputs, writes the same artifact keys and gives the same identity.
//
// The executor never writes a file's content, or any AWS error message, to a
// log line, a check or an outcome. Files are named with their size and the
// first 12 characters of their SHA-256; AWS failures with their error code and
// request id.
package resolve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/artifacts"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/hostrules"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const defaultParallel = 8

// Check names. The revalidate step and the web app read these.
const (
	checkServiceExists = "service exists"
	checkImageExists   = "image exists"
	checkConfigSource  = "config source"        // followed by " <file name>"
	checkDestination   = "destination readable" // followed by " <file name>"
	checkWrite         = "write permission"
	// checks of the services an ecs-shutdown or ecs-resume step covers
	checkScalingReadable = "scaling readable"
	checkSavedReadable   = "saved state readable"
	checkResumeCount     = "resume count known"
)

// Source reads the env-file repository. Plan 2's *github.Client satisfies it
// with repo written "owner/name".
type Source interface {
	BranchExists(ctx context.Context, repo, branch string) (bool, error)
	HeadCommit(ctx context.Context, repo, branch string) (string, error)
	ReadFile(ctx context.Context, repo, commit, path string) ([]byte, error)
}

// RefResolver is the part of the GitHub client a git-checkout step's plan
// uses: the commit a branch or tag name points at. *github.Client satisfies
// it; a Source that does not makes such a plan fail with a clear message.
type RefResolver interface {
	ResolveRef(ctx context.Context, repo, ref string) (string, error)
}

// WorkflowPlanner is the part of the GitHub client a github-workflow step's
// plan uses. *github.Client satisfies it; a Source that does not makes such a
// plan fail with a clear message.
type WorkflowPlanner interface {
	DefaultBranch(ctx context.Context, repo string) (string, error)
	ReadWorkflowFile(ctx context.Context, repo, ref, file string) ([]byte, error)
	CanStartWorkflows(ctx context.Context, repo, file string) (bool, error)
}

// ArtifactStore keeps the config copies. *artifacts.S3Store satisfies it.
type ArtifactStore interface {
	Put(ctx context.Context, runID int64, service, kind, name string, previous bool, data []byte) (key, sha256hex string, err error)
}

// Deps is what the executor needs.
type Deps struct {
	// AWS returns the deployment configuration for an account and region;
	// deploy.Provider.For satisfies it. The session name given is
	// "yumdrake-runner-run-<run id>".
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// Clients builds the clients over a configuration. Nil means NewClients(cfg, Options).
	Clients func(cfg aws.Config) Clients
	// GitHub returns the source for a repository owner.
	GitHub func(ctx context.Context, owner string) (Source, error)
	// Artifacts stores the copies, with the runner's own identity.
	Artifacts ArtifactStore
	// Inventory returns the inventory snapshot a run was planned against, by
	// id (store.SnapshotByID), not the active one.
	Inventory func(ctx context.Context, snapshotID int64) (spec.Inventory, error)
	// SourceRun returns a run by id (store.GetRun). A restore run reads the plan
	// of the run it restores through it.
	SourceRun func(ctx context.Context, runID int64) (store.Run, error)
	// RestoreScopes says what a run changed, service by service
	// (engine.LoadRestoreScopes). Nil treats every service of a restore as a
	// deploy to put back and no site as published.
	RestoreScopes func(ctx context.Context, runID int64) (engine.RestoreScopes, error)
	// Options are the deployment-wide AWS settings (emulator endpoint); they
	// decide how ECR repository URIs are parsed and S3 is addressed.
	Options awsx.Options
	// Parallel bounds how many services are resolved at once. Default 8.
	Parallel int
	// WorkspaceBucket is the run workspace bucket (YUMDRAKE_WORKSPACE_BUCKET);
	// empty means none, and a job whose steps use the workspace fails its plan.
	WorkspaceBucket string
	// RunCodeMissing names the runner settings a run-code step needs that are
	// not set (config.RunCode.Missing); a job with such a step fails its plan.
	RunCodeMissing []string
	// TerragruntSettings reads Admin, Terragrunt (store.LoadTerragruntSettings);
	// nil means Terragrunt is not configured and every terragrunt step fails its plan.
	TerragruntSettings func(ctx context.Context) (store.TerragruntSettings, error)
	// HelmSettings reads Admin, Helm (store.LoadHelmSettings); nil means Helm
	// is not configured and every helm step fails its plan.
	HelmSettings func(ctx context.Context) (store.HelmSettings, error)
	// HelmRepositories lists the private chart repositories of Admin, Helm
	// (store.ListHelmRepositories); nil means there are none.
	HelmRepositories func(ctx context.Context) ([]store.HelmRepository, error)
	// SecretByName reads one secret reference (store.SecretByName); nil means
	// no secret is known. SecretsAccount (YUMDRAKE_SECRETS_ACCOUNT) and
	// SecretsPrefix (YUMDRAKE_SECRETS_PREFIX) are what a pinned ARN must match.
	SecretByName                  func(ctx context.Context, name string) (store.Secret, error)
	SecretsAccount, SecretsPrefix string
	// TerraDuckTel returns the planner and the stored connection (without its
	// key) for a connection name; store.ErrNotFound means there is none. Nil
	// means a terraducktel-* step cannot be planned on this runner.
	TerraDuckTel func(ctx context.Context, connection string) (TerraDuckTelPlanner, store.TerraDuckTelConnection, error)
	// Snyk returns the client of the Snyk connection set up in Admin, Snyk; an
	// error wrapping store.ErrNotFound means there is none. Nil means no Snyk
	// connection can be read on this runner: a scan gate that names snyk and
	// a snyk-check step fail their plan.
	Snyk func(ctx context.Context) (snyk.API, error)
	// Now is the clock the rotate-by dates of secrets are judged by; nil means time.Now.
	Now func() time.Time
	// HTTPRequestAllow is the operator's list of private addresses an
	// http-request step may call (YUMDRAKE_HTTP_REQUEST_ALLOW); the plan's DNS
	// check judges every address of the URL's host against it.
	HTTPRequestAllow hostrules.Rules
	// HTTPRequestLookup resolves a host for that check; nil means the system
	// resolver. Tests set it to avoid the network.
	HTTPRequestLookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// BucketRegion learns the region of a bucket; nil means awsx.BucketRegion.
	BucketRegion func(ctx context.Context, bucket string) string
	// PromoteMaxBytes is the largest image an ecr-promote plan accepts
	// (YUMDRAKE_PROMOTE_MAX_BYTES); 0 means DefaultPromoteMaxBytes.
	PromoteMaxBytes int64
	// RetryBase is the first wait before revalidate repeats a transient AWS
	// call; each retry doubles it. Default 500 ms.
	RetryBase time.Duration
}

type executor struct{ d Deps }

// New returns the "resolve" executor.
func New(d Deps) runner.Executor {
	if d.Parallel < 1 {
		d.Parallel = defaultParallel
	}
	if d.BucketRegion == nil {
		options := d.Options
		d.BucketRegion = func(ctx context.Context, bucket string) string { return awsx.BucketRegion(ctx, options, bucket) }
	}
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config) Clients { return NewClients(cfg, options) }
	}
	return &executor{d: d}
}

// target is one service to resolve.
type target struct {
	name, group, version string
	// configBranch is the env-config branch the person chose for the group; ""
	// reads the branch named like the version.
	configBranch string
	// versionless is set for a service that only version-less steps cover (restart,
	// verify, shutdown, resume): there is no image to find and no config to read.
	versionless bool
	// skipConfig and skipVersion are set when every step that uses the service's
	// config files or the version is skipped for it by a when: the plan then does
	// not read the config or look up the image and the version (Job.ServiceWorkFor).
	skipConfig, skipVersion bool
	// shutdown and resume are set when an ecs-shutdown or ecs-resume step covers
	// the service's group; only then does the plan read its tags and scaling.
	// resumeCount is the largest count of a covering ecs-resume step (0: none).
	shutdown, resume bool
	resumeCount      int
	// scale is set when an ecs-scale step covers the group: the plan then reads
	// the tags and scaling to check the sizes against them.
	scale bool
	env   spec.ServiceEnv
	// steps are the steps of the service's group that use the generic actions;
	// the plan resolves their placeholders and reads and checks their S3 sides.
	steps []spec.Step
	// restore is set for a service of a restore run: what the run it
	// restores recorded about it. Nil for a deploy.
	restore *restoreOf
	// versions is the service's version rule; its From makes the plan check
	// that the chosen version exists there.
	versions spec.VersionRule
	// promotions are the ecr-promote steps of the group that a deploy of the
	// image needs (spec.Job.PromotionsFor): the image to deploy is the one they
	// bring, so the plan checks that and not the service's repository.
	promotions []spec.Step
	// promoteOnly is set when the group has an ecr-promote step and nothing in
	// it deploys the image: there is no deploy to check the image for, and the
	// destination is not expected to hold it yet.
	promoteOnly bool
	// deploys is set when an ecs-deploy step of the group runs for the service.
	// deployStrategy is the strategy those steps ask for ("" for none),
	// deployConflict says why they ask for different ones, and deployTimeout is
	// the largest timeout among them. The plan checks them against the service.
	deploys        bool
	deployStrategy string
	deployConflict string
	deployTimeout  time.Duration
}

// Execute resolves the run's selection into a manifest. See the package comment.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	run := task.Run
	if env.CancelRequested(ctx) {
		return queue.Outcome{State: "cancelled"}
	}
	var targets []target
	var header restoreHeader // set for a restore
	// The job and inventory a deploy was planned against, to find the accounts
	// its steps change besides the environment's own.
	var planJob spec.Job
	var planInv spec.Inventory
	// The values of the job's inputs, fixed when the run was created.
	var inputs map[string]string
	// Only a plan reads env files (a restore never does), so only it sets this.
	var configFallback bool
	if run.Kind == "restore" {
		var err error
		if header, targets, err = x.restoreTargets(ctx, run); err != nil {
			env.Log("error", "Could not work out the services to restore: "+err.Error())
			return failed("could not work out what to restore", err.Error())
		}
	} else {
		inv, err := x.d.Inventory(ctx, run.InventorySnapshotID)
		if err != nil {
			env.Log("error", fmt.Sprintf("Could not read inventory snapshot %d: %v", run.InventorySnapshotID, err))
			return failed("could not read the inventory snapshot", err.Error())
		}
		var job spec.Job
		if len(run.JobSnapshot) > 0 {
			if err = json.Unmarshal(run.JobSnapshot, &job); err != nil {
				env.Log("error", "Could not read the run's job snapshot: "+err.Error())
				return failed("could not read the run's job", err.Error())
			}
		}
		planJob, planInv = job, inv
		if inputs, err = engine.DecodeInputs(run.Inputs); err != nil {
			env.Log("error", "Could not read the run's inputs: "+err.Error())
			return failed("could not read the run's inputs", err.Error())
		}
		targets, err = targetsOf(run.Selection, job, inv, spec.Environment{Name: run.Environment, Label: run.Label, AWSAccount: run.AWSAccount}, inputs)
		if err != nil {
			env.Log("error", "Could not work out the services of the run: "+err.Error())
			return failed("the run's selection does not match its inventory snapshot", err.Error())
		}
		if environment, found := inv.Environment(run.Environment); found {
			configFallback = environment.UsesConfigFallback()
		}
	}
	env.Log("info", fmt.Sprintf("Resolving %d services for %s (%s) in account %s.", len(targets), run.Environment, run.Label, run.AWSAccount))

	r := &resolution{
		x: x, env: env, run: run, configFallback: configFallback, inputs: inputs, inventory: planInv,
		session: fmt.Sprintf("yumdrake-runner-run-%d", run.ID),
		clients: map[string]*clientsEntry{}, sources: map[string]*sourceEntry{},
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
		return failed("resolving was interrupted", ctx.Err().Error())
	}
	if env.CancelRequested(ctx) {
		return queue.Outcome{State: "cancelled"}
	}

	m := manifest.Manifest{
		RunID: run.ID, Environment: run.Environment, Label: run.Label, AWSAccount: run.AWSAccount,
		InventoryCommit: run.InventoryCommit, JobCommit: run.JobCommit,
		Services: make([]manifest.Service, 0, len(results)), Checks: []manifest.Check{},
	}
	if run.Kind == "restore" { // a restore pins what the run it restores was planned against
		m.RestoreOf, m.InventoryCommit, m.JobCommit = header.run, header.inventoryCommit, header.jobCommit
	}
	for _, res := range results {
		m.Services = append(m.Services, res.service)
		m.Checks = append(m.Checks, res.checks...)
	}
	// A freeze is a preflight check too (spec 7.3), so people see it while
	// planning and before approving. The queued-to-running check stays.
	// The freezes come with the leg: the orchestrator wrote them when it queued
	// the resolve, so the runner needs no access to the freezes themselves.
	active, err := store.FreezesFromInput(task.Leg.Input)
	if err != nil {
		env.Log("error", "Could not read the freezes: "+err.Error())
		return failed("could not read the freezes", err.Error())
	}
	if reason := store.FrozenReason(run, active); reason != "" {
		env.Log("error", "Frozen: "+reason)
		m.Checks = append(m.Checks, manifest.Check{Name: "Frozen", Status: "failed", Detail: reason})
	}
	{
		// A freeze on an environment of an account the run changes holds it too.
		var changes []spec.ForeignChange
		if run.Kind == "restore" {
			changes = x.restoreForeignChanges(ctx, run, results)
		} else {
			var sel engine.Selection
			if err := json.Unmarshal(run.Selection, &sel); err != nil {
				return failed("could not read the run's selection", err.Error())
			}
			var err error
			if changes, err = engine.ForeignChangesOfWithInputs(planJob, planInv, run.Environment, sel, inputs); err != nil {
				env.Log("error", "Could not work out the accounts the run changes: "+err.Error())
				return failed("could not work out the accounts the run changes", err.Error())
			}
		}
		for _, change := range changes {
			for _, foreign := range change.Environments {
				frozenRun := run
				frozenRun.Environment = foreign.Name
				if reason := store.FrozenReason(frozenRun, active); reason != "" {
					detail := fmt.Sprintf("%s (environment %s, account %s)", reason, foreign.Name, change.Account)
					env.Log("error", "Frozen: "+detail)
					m.Checks = append(m.Checks, manifest.Check{Name: "Frozen", Status: "failed", Detail: detail})
				}
			}
		}
	}
	if run.Kind != "restore" {
		tree, err := engine.DecodeTree(run.Tree)
		if err != nil {
			return failed("could not read the jobs the run starts", err.Error())
		}
		if m.Children, err = x.resolveChildren(ctx, env, run, active, tree, ""); err != nil {
			if ctx.Err() != nil {
				return failed("resolving was interrupted", ctx.Err().Error())
			}
			env.Log("error", "Could not plan the jobs the run starts: "+err.Error())
			return failed("could not plan the jobs the run starts", err.Error())
		}
	}
	m.ID = manifest.Identity(m)
	encoded, err := json.Marshal(m)
	if err != nil {
		return failed("could not encode the manifest", err.Error())
	}

	failedChecks := m.Failed()
	if len(failedChecks) == 0 {
		env.Log("ok", "Manifest "+m.ID[:12]+" resolved; every check passed or is not verifiable.")
		return queue.Outcome{State: "succeeded", Result: encoded}
	}
	lines := make([]string, len(failedChecks))
	for i, c := range failedChecks {
		lines[i] = fmt.Sprintf("%s: %s: %s", c.Service, c.Name, c.Detail)
		if c.Service == "" { // a check about the run, not a service
			lines[i] = fmt.Sprintf("%s: %s", c.Name, c.Detail)
		}
	}
	env.Log("error", fmt.Sprintf("Preflight failed: %d checks.", len(failedChecks)))
	return queue.Outcome{
		State:         "failed",
		FailureShort:  fmt.Sprintf("preflight failed: %d checks", len(failedChecks)),
		FailureDetail: strings.Join(lines, "\n"),
		Result:        encoded,
	}
}

func failed(short, detail string) queue.Outcome {
	return queue.Outcome{State: "failed", FailureShort: short, FailureDetail: detail}
}

// targetsOf lists the selected services, sorted by name, with the version
// each gets (the service's override, else its group's) and its entry for the
// environment in the inventory snapshot. A service of a group that needs no
// version (see spec.Job.GroupNeedsVersion) may have none.
func targetsOf(rawSelection []byte, job spec.Job, inv spec.Inventory, environmentOf spec.Environment, inputs map[string]string) ([]target, error) {
	environment := environmentOf.Name
	var selection engine.Selection
	if err := json.Unmarshal(rawSelection, &selection); err != nil {
		return nil, fmt.Errorf("decode the selection: %w", err)
	}
	groups := make([]string, 0, len(selection))
	for group := range selection {
		groups = append(groups, group)
	}
	sort.Strings(groups)

	chosen := map[string]target{}
	for _, group := range groups {
		choice := selection[group]
		for name, override := range choice.Services {
			version := override
			if version == "" {
				version = choice.Version
			}
			versionless := version == "" && !job.GroupNeedsVersion(group)
			if version == "" && !versionless {
				return nil, fmt.Errorf("service %q has no version", name)
			}
			if version != "" {
				if err := inv.Services[name].Versions.CheckVersion(name, version); err != nil {
					return nil, err
				}
			}
			entry, ok := inv.Services[name].Environments[environment]
			if !ok {
				return nil, fmt.Errorf("service %q has no entry for environment %q in the inventory snapshot", name, environment)
			}
			// A step skipped for this service by its when covers nothing; one whose
			// when cannot be evaluated stays, so that the plan reports why.
			values := spec.PlaceholderValuesWithInputs(environmentOf, name, entry.Vars, version, "", inputs)
			runs := func(step spec.Step) bool {
				applies, err := step.RunsFor(entry, values)
				return err != nil || applies
			}
			if strings.Contains(version, "/") {
				// A branch version cannot become an image tag, an S3 key or a URL path.
				var problems []string
				for _, step := range job.AllSteps() {
					if step.Group != group || !runs(step) {
						continue
					}
					for _, problem := range step.SlashVersionProblems() {
						problems = append(problems, fmt.Sprintf("step %q for service %q: %s", step.Name, name, problem))
					}
				}
				if len(problems) > 0 {
					return nil, errors.New(strings.Join(problems, "\n"))
				}
			}
			shutdown, resume, resumeCount := coverage(job, group, runs)
			work := job.ServiceWorkFor(group, runs)
			scale := groupHasStep(job, group, "ecs-scale", runs)
			deploys, deployStrategy, deployConflict, deployTimeout := deployStrategyOf(job, group, runs)
			if prior, dup := chosen[name]; dup {
				if prior.version != version {
					return nil, fmt.Errorf("service %q is selected in groups %q and %q with different versions", name, prior.group, group)
				}
				prior.shutdown, prior.resume = prior.shutdown || shutdown, prior.resume || resume
				prior.resumeCount = max(prior.resumeCount, resumeCount)
				prior.scale = prior.scale || scale
				prior.skipConfig, prior.skipVersion = prior.skipConfig && !work.Config, prior.skipVersion && !work.Version
				prior.deploys = prior.deploys || deploys
				prior.deployTimeout = max(prior.deployTimeout, deployTimeout)
				if prior.deployConflict == "" {
					prior.deployConflict = deployConflict
				}
				switch {
				case prior.deployStrategy == "":
					prior.deployStrategy = deployStrategy
				case deployStrategy != "" && deployStrategy != prior.deployStrategy && prior.deployConflict == "":
					prior.deployConflict = fmt.Sprintf("service %q is deployed by groups %q and %q with different strategies", name, prior.group, group)
				}
				chosen[name] = prior
				continue
			}
			chosen[name] = target{
				name: name, group: group, version: version, configBranch: choice.ConfigBranch, versionless: versionless, skipConfig: !work.Config, skipVersion: !work.Version, env: entry, versions: inv.Services[name].Versions,
				shutdown: shutdown, resume: resume, resumeCount: resumeCount, scale: scale, steps: genericSteps(job, group, runs),
				promotions: job.PromotionsFor(group, runs), promoteOnly: job.GroupHasPromote(group, runs) && !job.GroupDeploysImage(group, runs),
				deploys: deploys, deployStrategy: deployStrategy, deployConflict: deployConflict, deployTimeout: deployTimeout,
			}
		}
	}
	if len(chosen) == 0 {
		return nil, errors.New("no service is selected")
	}
	targets := make([]target, 0, len(chosen))
	for _, t := range chosen {
		targets = append(targets, t)
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].name < targets[j].name })
	return targets, nil
}

// genericSteps lists the steps of the group that use the actions whose
// placeholders and S3 sides the plan resolves.
func genericSteps(job spec.Job, group string, runs func(spec.Step) bool) []spec.Step {
	var steps []spec.Step
	for _, step := range job.AllSteps() {
		if step.Group != group || !runs(step) {
			continue
		}
		switch step.Use {
		case "s3-action", "git-checkout", "ecr-promote", spec.UseSnykCheck, "run-code", "s3-publish", "cf-invalidation", "cf-origin", "route53-record", "ec2-action", "ssm-command", "asg-action", "rds-action", "lambda-deploy", "lambda-invoke", spec.ActionLambdaAlias, spec.ActionLambdaShift, spec.ActionLambdaCheck, "events-rule", "ecs-scale", "ecs-run-task", "log-check", "github-workflow", "slack-message", "http-request", spec.ActionTerragruntPlan, spec.ActionTerragruntApply, spec.ActionHelmDiff, spec.ActionHelmUpgrade, spec.ActionHelmRollback, spec.ActionHelmUninstall, spec.ActionK8sJob, spec.ActionK8sRestart, spec.ActionK8sScale, spec.ActionK8sShutdown, spec.ActionK8sResume, spec.ActionK8sWait, spec.ActionK8sApply, spec.ActionK8sCronJob, spec.ActionEKSNodegroup, spec.ActionEKSAddon, spec.UseTerraDuckTelApply, spec.UseTerraDuckTelPlan, spec.UseTerraDuckTelDrift:
			steps = append(steps, step)
		case "verify":
			if step.URL != "" || step.Health {
				steps = append(steps, step)
			}
		}
	}
	return steps
}

// groupHasStep says whether the job has a step of the action for the group
// that runs for the service.
func groupHasStep(job spec.Job, group, use string, runs func(spec.Step) bool) bool {
	for _, step := range job.AllSteps() {
		if step.Group == group && step.Use == use && runs(step) {
			return true
		}
	}
	return false
}

// coverage says whether the job has an ecs-shutdown or an ecs-resume step for
// the group, and the largest count of its ecs-resume steps.
func coverage(job spec.Job, group string, runs func(spec.Step) bool) (shutdown, resume bool, resumeCount int) {
	for _, step := range job.AllSteps() {
		if step.Group != group || !runs(step) {
			continue
		}
		switch step.Use {
		case "ecs-shutdown":
			shutdown = true
		case "ecs-resume":
			resume = true
			resumeCount = max(resumeCount, step.Count)
		}
	}
	return shutdown, resume, resumeCount
}

// resolution is the state shared by the services of one attempt.
type resolution struct {
	x       *executor
	env     runner.Env
	run     store.Run
	session string
	// configFallback is the environment's setting, read from the inventory
	// snapshot the run was planned against.
	configFallback bool
	// inventory is that snapshot, for what a step looks up in it (the run
	// locations of run-code steps); empty for a restore.
	inventory spec.Inventory
	// inputs are the values of the job's inputs, fixed when the run was created.
	inputs map[string]string
	// artifactPrefix keeps the copies a child job's plan stores apart from the
	// run's own ("" for the run itself).
	artifactPrefix string
	// childRunToken is {run} for a job that another job starts (see engine.ChildRunToken).
	childRunToken string

	// terragrunt is Admin, Terragrunt, read once per run.
	terragrunt terragruntSettings
	// helm is Admin, Helm (settings and repositories), read once per run.
	helm helmAdmin

	mu      sync.Mutex
	clients map[string]*clientsEntry // by account and region
	sources map[string]*sourceEntry  // by repository owner
}

type clientsEntry struct {
	once sync.Once
	c    Clients
	err  error
}

type sourceEntry struct {
	once sync.Once
	s    Source
	err  error
}

// clientsFor returns the clients of the run's account in region.
func (r *resolution) clientsFor(ctx context.Context, region string) (Clients, error) {
	return r.clientsForAccount(ctx, r.run.AWSAccount, region)
}

// clientsForAccount returns the clients that sign in to account in region. The
// credential request is made, and logged, once per account and region. A step
// that reads or writes another account's bucket gets that account's own
// credential, never the environment's.
func (r *resolution) clientsForAccount(ctx context.Context, account, region string) (Clients, error) {
	key := account + "/" + region
	r.mu.Lock()
	entry, ok := r.clients[key]
	if !ok {
		entry = &clientsEntry{}
		r.clients[key] = entry
	}
	r.mu.Unlock()
	entry.once.Do(func() {
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		defer cancel()
		cfg, err := r.x.d.AWS(callCtx, account, region, r.session)
		if err == nil {
			clients := r.x.d.Clients(cfg)
			// A credential of another account would read that account's services.
			if err = CheckCallerAccount(callCtx, clients, account); err == nil {
				entry.c = clients
			}
		}
		if err != nil {
			entry.err = err
			r.env.Log("error", "Credentials for account "+account+" in "+region+": "+ErrorDetail("sign-in", err))
			return
		}
		r.env.Log("info", "Credentials for account "+account+" in "+region+": ok.")
	})
	return entry.c, entry.err
}

func (r *resolution) sourceFor(ctx context.Context, owner string) (Source, error) {
	r.mu.Lock()
	entry, ok := r.sources[owner]
	if !ok {
		entry = &sourceEntry{}
		r.sources[owner] = entry
	}
	r.mu.Unlock()
	entry.once.Do(func() {
		entry.s, entry.err = r.x.d.GitHub(ctx, owner)
		if entry.err != nil {
			// The factory's error text is not echoed: only its own wiring knows
			// whether it is free of credentials, and the log must not depend on that.
			r.env.Log("error", "GitHub access for "+owner+" failed.")
		}
	})
	return entry.s, entry.err
}

type serviceResult struct {
	service manifest.Service
	checks  []manifest.Check
}

// serviceRun resolves one service and collects its checks.
type serviceRun struct {
	r      *resolution
	t      target
	region string // where the service runs; S3 is read there too
	// serviceOK is set when the "service exists" check passed.
	serviceOK bool
	// ecsService and taskDefinition are what the "service exists" check read,
	// kept for the steps that plan against them (ecs-run-task); nil until it passed.
	ecsService     *ecstypes.Service
	taskDefinition *ecstypes.TaskDefinition

	svc                 manifest.Service
	core, sources, dest []manifest.Check
	// promoted holds the plan of each ecr-promote step already made, by step name.
	promoted map[string]manifest.StepPlan
	// records holds each Route 53 record set as the route53-record steps planned so far leave it.
	records map[recordKey]*recordState
}

func (r *resolution) resolveService(ctx context.Context, t target) (result serviceResult) {
	s := &serviceRun{r: r, t: t}
	s.svc = manifest.Service{
		Name: t.name, Group: t.group, Version: t.version,
		ECSService: t.env.ECSService, ECRRepository: t.env.ECRRepository, Config: []manifest.ConfigItem{},
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			s.logf("error", "internal error while resolving this service; the details are not logged")
			s.core = append(s.core, manifest.Check{Name: "internal error", Service: t.name, Status: "failed", Detail: "the resolver stopped unexpectedly"})
			result = s.result()
		}
	}()

	if t.restore != nil {
		s.restore(ctx)
		return s.result()
	}
	// A service without ECS fields (a static site) has no service to find and no
	// task definition to remember.
	if t.env.HasECS() {
		s.checkService(ctx)
		s.checkDeploymentStrategy()
	}
	if (t.shutdown || t.resume || t.scale) && t.env.HasECS() {
		s.inspectScaling(ctx)
	}
	if t.versionless {
		s.svc.ECRRepository = "" // nothing deploys an image, so the manifest names none
		s.planSteps(ctx)
		return s.result()
	}
	if t.skipVersion {
		s.svc.ECRRepository = "" // no step that runs deploys an image
	} else {
		if t.env.HasECS() && !t.promoteOnly {
			s.checkImage(ctx)
		}
		if t.versions.From != "" {
			s.checkVersionExists(ctx)
		}
	}
	if !t.skipConfig {
		for _, f := range t.env.EnvFiles {
			s.envFile(ctx, f)
		}
		for _, f := range t.env.Tomls {
			s.toml(ctx, f)
		}
	}
	s.add(&s.dest, checkWrite, "not_verified", "cannot be proven without writing; the first write is the proof")
	s.planSteps(ctx)
	return s.result()
}

func (s *serviceRun) result() serviceResult {
	checks := append(append(append([]manifest.Check{}, s.core...), s.sources...), s.dest...)
	return serviceResult{service: s.svc, checks: checks}
}

func (s *serviceRun) add(into *[]manifest.Check, name, status, detail string) {
	*into = append(*into, manifest.Check{Name: name, Service: s.t.name, Status: status, Detail: detail})
	level := map[string]string{"passed": "ok", "failed": "error", "not_verified": "warn", "warning": "warn"}[status]
	s.logf(level, "Check %q: %s. %s", name, strings.ReplaceAll(status, "_", " "), detail)
}

func (s *serviceRun) logf(level, format string, args ...any) {
	s.r.env.Log(level, "["+s.t.name+"] "+fmt.Sprintf(format, args...))
}

// call logs an AWS or GitHub call with its outcome and returns its error.
// The call runs under CallTimeout, derived from the leg's context.
func (s *serviceRun) call(ctx context.Context, operation, subject string, fn func(ctx context.Context) error) error {
	callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	err := fn(callCtx)
	if err != nil {
		s.logf("error", "%s %s: %s", operation, subject, ErrorDetail(APIOf(err, operation), err))
		return err
	}
	s.logf("info", "%s %s: ok", operation, subject)
	return nil
}

// --- ECS --------------------------------------------------------------------

func (s *serviceRun) checkService(ctx context.Context) {
	ref, err := awsx.ParseECSService(s.t.env.ECSService)
	if err != nil {
		s.add(&s.core, checkServiceExists, "failed", err.Error())
		return
	}
	s.region = ref.Region
	if ref.Account != s.r.run.AWSAccount {
		s.add(&s.core, checkServiceExists, "failed", fmt.Sprintf("the service is in account %s, not the environment's account %s", ref.Account, s.r.run.AWSAccount))
		return
	}
	clients, err := s.r.clientsFor(ctx, ref.Region)
	if err != nil {
		s.add(&s.core, checkServiceExists, "failed", ErrorDetail("sign-in", err))
		return
	}

	var described *ecs.DescribeServicesOutput
	err = s.call(ctx, "ecs:DescribeServices", ref.Service, func(ctx context.Context) (callErr error) {
		described, callErr = clients.ECS.DescribeServices(ctx, &ecs.DescribeServicesInput{
			Cluster: aws.String(ref.Cluster), Services: []string{ref.Service},
		})
		return callErr
	})
	if err != nil {
		s.add(&s.core, checkServiceExists, "failed", ErrorDetail("ecs:DescribeServices", err))
		return
	}
	// Only a service of the environment's account and region counts; a name
	// alone never matches. ECS answers with the service asked for, so when
	// exactly one in-scope service comes back it is that one.
	var candidates []*ecstypes.Service
	var outOfScope []string
	for i := range described.Services {
		candidate := &described.Services[i]
		if problem := ARNScopeProblem(aws.ToString(candidate.ServiceArn), s.r.run.AWSAccount, ref.Region); problem != "" {
			outOfScope = append(outOfScope, problem)
			continue
		}
		candidates = append(candidates, candidate)
	}
	var found *ecstypes.Service
	for _, candidate := range candidates {
		if aws.ToString(candidate.ServiceArn) == s.t.env.ECSService || aws.ToString(candidate.ServiceName) == ref.Service {
			found = candidate
			break
		}
	}
	if found == nil && len(candidates) == 1 && len(outOfScope) == 0 {
		found = candidates[0]
	}
	if found == nil && len(outOfScope) > 0 {
		s.add(&s.core, checkServiceExists, "failed", fmt.Sprintf("service %s in cluster %s was refused: %s", ref.Service, ref.Cluster, outOfScope[0]))
		return
	}
	if found == nil {
		reason := "not found"
		if len(described.Failures) > 0 {
			reason = strings.ToLower(aws.ToString(described.Failures[0].Reason))
		}
		s.add(&s.core, checkServiceExists, "failed", fmt.Sprintf("service %s in cluster %s: %s", ref.Service, ref.Cluster, reason))
		return
	}
	if status := aws.ToString(found.Status); status != "ACTIVE" {
		s.add(&s.core, checkServiceExists, "failed", fmt.Sprintf("service %s is %s, not ACTIVE", ref.Service, status))
		return
	}
	taskDefinition := aws.ToString(found.TaskDefinition)
	if taskDefinition == "" {
		s.add(&s.core, checkServiceExists, "failed", "the service reports no task definition")
		return
	}

	var td *ecs.DescribeTaskDefinitionOutput
	err = s.call(ctx, "ecs:DescribeTaskDefinition", taskDefinition, func(ctx context.Context) (callErr error) {
		td, callErr = clients.ECS.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{
			TaskDefinition: aws.String(taskDefinition), Include: []ecstypes.TaskDefinitionField{ecstypes.TaskDefinitionFieldTags},
		})
		return callErr
	})
	if err != nil {
		s.add(&s.core, checkServiceExists, "failed", ErrorDetail("ecs:DescribeTaskDefinition", err))
		return
	}
	s.svc.PreviousTaskDefinition = taskDefinition
	s.svc.PreviousVersion = previousVersion(td, s.t.env.ECRRepository)
	s.serviceOK = true
	s.ecsService, s.taskDefinition = found, td.TaskDefinition
	s.add(&s.core, checkServiceExists, "passed", "ACTIVE, running "+taskDefinition)
}

// previousVersion is the version the service runs now: the "version" tag of
// its task definition, else the tag of the container image that comes from the
// service's repository, else the first tagged container image. "" if unknown.
func previousVersion(td *ecs.DescribeTaskDefinitionOutput, repositoryURI string) string {
	for _, tag := range td.Tags {
		if aws.ToString(tag.Key) == "version" || aws.ToString(tag.Key) == "yumdrake:version" {
			return aws.ToString(tag.Value)
		}
	}
	if td.TaskDefinition == nil {
		return ""
	}
	repoName := repositoryURI
	if i := strings.Index(repositoryURI, "/"); i >= 0 {
		repoName = repositoryURI[i+1:]
	}
	first := ""
	for _, container := range td.TaskDefinition.ContainerDefinitions {
		image := aws.ToString(container.Image)
		tag := imageTag(image)
		if tag == "" {
			continue
		}
		if strings.HasSuffix(strings.TrimSuffix(image, ":"+tag), "/"+repoName) {
			return tag
		}
		if first == "" {
			first = tag
		}
	}
	return first
}

// imageTag returns the tag of an image reference, "" for none or a digest.
func imageTag(image string) string {
	if strings.Contains(image, "@") {
		return ""
	}
	slash := strings.LastIndex(image, "/")
	if colon := strings.LastIndex(image, ":"); colon > slash {
		return image[colon+1:]
	}
	return ""
}

// --- ECR --------------------------------------------------------------------

func (s *serviceRun) checkImage(ctx context.Context) {
	if len(s.t.promotions) > 0 {
		s.checkPromotedImage(ctx)
		return
	}
	ref, err := awsx.ParseECRRepository(s.t.env.ECRRepository, s.r.x.d.Options)
	if err != nil {
		s.add(&s.core, checkImageExists, "failed", err.Error())
		return
	}
	if s.region == "" {
		s.region = ref.Region // the service ARN was unusable; S3 follows the repository
	}
	clients, err := s.r.clientsFor(ctx, ref.Region)
	if err != nil {
		s.add(&s.core, checkImageExists, "failed", ErrorDetail("sign-in", err))
		return
	}
	var out *ecr.DescribeImagesOutput
	err = s.call(ctx, "ecr:DescribeImages", ref.Name+":"+s.t.version, func(ctx context.Context) (callErr error) {
		out, callErr = clients.ECR.DescribeImages(ctx, &ecr.DescribeImagesInput{
			RegistryId: aws.String(ref.Account), RepositoryName: aws.String(ref.Name),
			ImageIds: []ecrtypes.ImageIdentifier{{ImageTag: aws.String(s.t.version)}},
		})
		return callErr
	})
	if err != nil {
		s.add(&s.core, checkImageExists, "failed", fmt.Sprintf("tag %s in %s: %s", s.t.version, ref.Name, ErrorDetail("ecr:DescribeImages", err)))
		return
	}
	digest, problem := imageDigestOf(out, ref.Name, s.t.version)
	if problem != "" {
		s.add(&s.core, checkImageExists, "failed", problem)
		return
	}
	s.svc.ImageDigest = digest
	s.add(&s.core, checkImageExists, "passed", fmt.Sprintf("tag %s is %s", s.t.version, digest))
}

// imageDigestOf is the digest an ECR DescribeImages answer names for a tag. One
// digest can come back as several entries (one per tag), so they are grouped;
// none, or more than one digest, is a problem in words.
func imageDigestOf(out *ecr.DescribeImagesOutput, repository, tag string) (digest, problem string) {
	digests := map[string]bool{}
	for _, detail := range out.ImageDetails {
		if found := aws.ToString(detail.ImageDigest); found != "" {
			digests[found] = true
		}
	}
	switch len(digests) {
	case 0:
		return "", fmt.Sprintf("no image with tag %s in repository %s", tag, repository)
	case 1:
		for found := range digests {
			return found, ""
		}
	}
	return "", fmt.Sprintf("tag %s in repository %s names %d different images", tag, repository, len(digests))
}

// --- config -----------------------------------------------------------------

// fileFact is a file read from a source or a destination.
type fileFact struct {
	data []byte
	sum  string
}

func factOf(data []byte) fileFact {
	sum := sha256.Sum256(data)
	return fileFact{data: data, sum: hex.EncodeToString(sum[:])}
}

// describe is how a file is named in logs and checks: size and a short checksum.
func (f fileFact) describe() string {
	return fmt.Sprintf("%d bytes, sha256 %s", len(f.data), f.sum[:12])
}

func (s *serviceRun) envFile(ctx context.Context, f spec.EnvFile) {
	item := manifest.ConfigItem{Kind: "env", Name: f.Name, Source: f.Source, Destination: f.Destination, Change: "unknown"}
	name := checkConfigSource + " " + f.Name
	content, detail := s.readEnvSource(ctx, f, &item)
	if detail != "" {
		s.add(&s.sources, name, "failed", detail)
	} else if s.storeSource(ctx, &item, content, name) {
		s.add(&s.sources, name, "passed", s.envDetail(item, content))
	}
	s.destination(ctx, &item, content)
	s.svc.Config = append(s.svc.Config, item)
}

func (s *serviceRun) envDetail(item manifest.ConfigItem, content fileFact) string {
	if item.Fallback {
		return fmt.Sprintf("branch %s does not exist; fell back to %s at commit %s (%s)", BranchFor(s.t.version), item.Branch, item.Commit, content.describe())
	}
	if item.BranchChosen {
		return fmt.Sprintf("chosen branch %s at commit %s (%s)", item.Branch, item.Commit, content.describe())
	}
	return fmt.Sprintf("branch %s at commit %s (%s)", item.Branch, item.Commit, content.describe())
}

// readEnvSource decides the branch, then reads the file at the branch's head
// commit. A non-empty detail is the failure.
func (s *serviceRun) readEnvSource(ctx context.Context, f spec.EnvFile, item *manifest.ConfigItem) (fileFact, string) {
	owner, rest, _ := strings.Cut(f.Source, "/")
	repoName, path, found := strings.Cut(rest, "/")
	if owner == "" || repoName == "" || !found || path == "" {
		return fileFact{}, fmt.Sprintf("source %q is not <owner>/<repo>/<path>", f.Source)
	}
	repo := owner + "/" + repoName
	source, err := s.r.sourceFor(ctx, owner)
	if err != nil {
		return fileFact{}, "no GitHub access for " + owner
	}

	branchExists := func(branch string) (bool, string) {
		var exists bool
		if err := s.call(ctx, "github:BranchExists", repo+"@"+branch, func(ctx context.Context) (callErr error) {
			exists, callErr = source.BranchExists(ctx, repo, branch)
			return callErr
		}); err != nil {
			return false, "could not look up branch " + branch + ": " + githubDetail(err)
		}
		return exists, ""
	}

	var branch string
	if chosen := s.t.configBranch; chosen != "" {
		// An explicit choice is never replaced: no config fallback.
		exists, detail := branchExists(chosen)
		if detail != "" {
			return fileFact{}, detail
		}
		if !exists {
			return fileFact{}, fmt.Sprintf("branch %q does not exist in %s (chosen as the config branch)", chosen, repo)
		}
		branch = chosen
		item.Branch, item.BranchChosen = branch, true
	} else {
		versionBranch := BranchFor(s.t.version)
		exists, detail := branchExists(versionBranch)
		if detail != "" {
			return fileFact{}, detail
		}
		chosenBranch, fallback, ok := ChooseBranch(exists, s.r.configFallback)
		if !ok {
			return fileFact{}, fmt.Sprintf("branch %s does not exist in %s and environment %q has config fallback off", versionBranch, repo, s.r.run.Environment)
		}
		branch = versionBranch
		if chosenBranch != "" {
			branch = chosenBranch
		}
		item.Branch, item.Fallback = branch, fallback
	}

	var commit string
	if err := s.call(ctx, "github:HeadCommit", repo+"@"+branch, func(ctx context.Context) (callErr error) {
		commit, callErr = source.HeadCommit(ctx, repo, branch)
		return callErr
	}); err != nil {
		return fileFact{}, "could not read the head of branch " + branch + ": " + githubDetail(err)
	}
	item.Commit = commit

	var data []byte
	if err := s.call(ctx, "github:ReadFile", fmt.Sprintf("%s %s@%s", f.Name, repo, commit), func(ctx context.Context) (callErr error) {
		data, callErr = source.ReadFile(ctx, repo, commit, path)
		return callErr
	}); err != nil {
		return fileFact{}, fmt.Sprintf("could not read %s on branch %s at commit %s: %s", path, branch, commit, githubDetail(err))
	}
	fact := factOf(data)
	s.logf("info", "Env file %s (source): %s", f.Name, fact.describe())
	return fact, ""
}

func githubDetail(err error) string {
	var limited *github.RateLimitError
	switch {
	case errors.Is(err, github.ErrNotFound):
		return "not found"
	case errors.As(err, &limited):
		return "rate limited"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "interrupted"
	default:
		return err.Error() // the client's errors carry the method, path and status only
	}
}

func (s *serviceRun) toml(ctx context.Context, f spec.Toml) {
	item := manifest.ConfigItem{Kind: "toml", Name: f.Name, Source: f.Source, Destination: f.Destination, Change: "unknown"}
	name := checkConfigSource + " " + f.Name
	var content fileFact
	ref, err := awsx.ParseS3(f.Source)
	switch {
	case err != nil:
		s.add(&s.sources, name, "failed", err.Error())
	default:
		data, version, found, err := s.getObject(ctx, ref, f.Name+" source", f.SourceAccount)
		switch {
		case err != nil:
			s.add(&s.sources, name, "failed", "could not read "+f.Source+": "+err.Error())
		case !found:
			s.add(&s.sources, name, "failed", f.Source+" does not exist")
		default:
			content = factOf(data)
			item.SourceVersionID = version
			s.logf("info", "TOML %s (source): %s", f.Name, content.describe())
			if s.storeSource(ctx, &item, content, name) {
				detail := content.describe()
				if version != "" {
					detail += ", version " + version
				}
				s.add(&s.sources, name, "passed", detail)
			}
		}
	}
	s.destination(ctx, &item, content)
	s.svc.Config = append(s.svc.Config, item)
}

// storeSource records the file's checksum and size and stores its copy. On a
// failure it adds the failed check under name and reports false.
func (s *serviceRun) storeSource(ctx context.Context, item *manifest.ConfigItem, content fileFact, name string) bool {
	item.SHA256, item.Size = content.sum, int64(len(content.data))
	key, err := s.put(ctx, item, false, content)
	if err != nil {
		s.add(&s.sources, name, "failed", err.Error())
		return false
	}
	item.ArtifactKey = key
	return true
}

// put stores one copy and checks the store's checksum against ours.
func (s *serviceRun) put(ctx context.Context, item *manifest.ConfigItem, previous bool, content fileFact) (string, error) {
	var key, sum string
	label := item.Name + " copy"
	if previous {
		label = item.Name + " previous copy"
	}
	err := s.call(ctx, "artifacts:Put", label, func(ctx context.Context) (callErr error) {
		key, sum, callErr = s.r.x.d.Artifacts.Put(ctx, s.r.run.ID, s.r.artifactPrefix+s.t.name, item.Kind, item.Name, previous, content.data)
		return callErr
	})
	switch {
	case errors.Is(err, artifacts.ErrTooLarge):
		return "", fmt.Errorf("%s is larger than the %d byte limit", item.Name, artifacts.MaxObjectBytes)
	case err != nil:
		return "", errors.New(ErrorDetail("storing the copy of "+item.Name, err))
	case sum != content.sum:
		return "", fmt.Errorf("the artifact store computed a different checksum for %s", item.Name)
	}
	return key, nil
}

// destination reads what the destination holds now, keeps a copy of it and
// sets the item's change and key diff against content (the new file, which may
// be absent when its source failed).
func (s *serviceRun) destination(ctx context.Context, item *manifest.ConfigItem, content fileFact) {
	name := checkDestination + " " + item.Name
	ref, err := awsx.ParseS3(item.Destination)
	if err != nil {
		s.add(&s.dest, name, "failed", err.Error())
		return
	}
	data, _, found, err := s.getObject(ctx, ref, item.Name+" destination", "")
	if err != nil {
		s.add(&s.dest, name, "failed", "could not read "+item.Destination+": "+err.Error())
		return
	}
	if !found {
		item.PreviousExists = false
		if content.sum != "" {
			item.Change = "new"
		}
		s.add(&s.dest, name, "passed", "does not exist yet")
		return
	}
	previous := factOf(data)
	s.logf("info", "%s %s (destination, previous): %s", strings.ToUpper(item.Kind), item.Name, previous.describe())
	item.PreviousExists, item.PreviousSHA256 = true, previous.sum
	key, err := s.put(ctx, item, true, previous)
	if err != nil {
		s.add(&s.dest, name, "failed", err.Error())
		return
	}
	item.PreviousArtifactKey = key
	switch content.sum {
	case "":
		// The new file is unknown; the source check has failed already.
	case previous.sum:
		item.Change = "unchanged"
	default:
		item.Change = "changed"
		if item.Kind == "env" {
			diff := manifest.EnvKeyDiff(previous.data, content.data)
			item.Keys = &diff
		}
	}
	s.add(&s.dest, name, "passed", "readable, "+previous.describe())
}

// getObject reads an S3 object, at most artifacts.MaxObjectBytes of it. A
// missing object is found == false, not an error. The error text is safe to
// show: it carries the AWS code and request id and nothing else.
//
// account is the account whose credential reads it: "" is the environment's.
func (s *serviceRun) getObject(ctx context.Context, ref awsx.S3Ref, label, account string) (data []byte, versionID string, found bool, err error) {
	// A bucket is read in its own region: config buckets often sit in another
	// region than the service. The service's region is only the fallback when
	// the bucket's region cannot be learned.
	region := s.r.x.d.BucketRegion(ctx, ref.Bucket)
	if region == "" {
		region = s.region
	}
	if region == "" {
		if !s.t.env.HasECS() {
			return nil, "", false, errors.New("could not find the region of bucket " + ref.Bucket)
		}
		return nil, "", false, errors.New("the region is unknown")
	}
	if account == "" {
		account = s.r.run.AWSAccount
	}
	clients, err := s.r.clientsForAccount(ctx, account, region)
	if err != nil {
		return nil, "", false, errors.New(ErrorDetail("sign-in", err))
	}
	// The body is read inside the call: its context must outlive the read.
	found = true
	var readErr error
	callErr := s.call(ctx, "s3:GetObject", fmt.Sprintf("s3://%s/%s (%s)", ref.Bucket, ref.Key, label), func(ctx context.Context) error {
		out, err := clients.S3.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(ref.Bucket), Key: aws.String(ref.Key)})
		if isMissing(err) {
			found = false
			return nil
		}
		if err != nil {
			return err
		}
		defer func() { _ = out.Body.Close() }()
		versionID = aws.ToString(out.VersionId)
		data, readErr = readLimited(out.Body)
		return nil
	})
	switch {
	case callErr != nil:
		return nil, "", false, errors.New(ErrorDetail("s3:GetObject", callErr))
	case !found:
		s.logf("info", "s3:GetObject %s: the object does not exist", label)
		return nil, "", false, nil
	case readErr != nil:
		return nil, "", false, readErr
	}
	return data, versionID, true, nil
}

// IsMissing reports whether err says an object or stored copy is not there
// (an S3 "no such key", or a missing file of the directory store).
func IsMissing(err error) bool { return isMissing(err) }

func isMissing(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	var noKey *s3types.NoSuchKey
	var notFound *s3types.NotFound
	if errors.As(err, &noKey) || errors.As(err, &notFound) {
		return true
	}
	switch ErrorCode(err) {
	case "NoSuchKey", "NotFound":
		return true
	}
	return false
}

// readLimited reads a body of at most artifacts.MaxObjectBytes.
func readLimited(body io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, artifacts.MaxObjectBytes+1))
	if err != nil {
		return nil, errors.New("reading the object failed")
	}
	if len(data) > artifacts.MaxObjectBytes {
		return nil, fmt.Errorf("the object is larger than the %d byte limit", artifacts.MaxObjectBytes)
	}
	return data, nil
}
