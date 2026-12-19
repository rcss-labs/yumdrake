// Package runnerapp wires the runner's real step executors (resolve,
// revalidate, copy-config, ecs-deploy, ecs-restart, verify, ecs-shutdown and
// ecs-resume, ec2-action, ssm-command, asg-action, eks-nodegroup, eks-addon
// and events-rule). cmd/runner and the
// end-to-end tests both call RegisterExecutors, so the tests cover the same
// wiring production uses. Only the runner may import it: it builds deployment
// credentials (internal/awsx/deploy), which the orchestrator must never reach.
package runnerapp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/app"
	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/artifacts"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/awsx/deploy"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/asgaction"
	"github.com/rcss-labs/yumdrake/internal/steps/cfinvalidation"
	"github.com/rcss-labs/yumdrake/internal/steps/cforigin"
	"github.com/rcss-labs/yumdrake/internal/steps/copyconfig"
	"github.com/rcss-labs/yumdrake/internal/steps/ec2action"
	"github.com/rcss-labs/yumdrake/internal/steps/ecrpromote"
	"github.com/rcss-labs/yumdrake/internal/steps/ecsdeploy"
	"github.com/rcss-labs/yumdrake/internal/steps/ecsruntask"
	"github.com/rcss-labs/yumdrake/internal/steps/ecsservice"
	"github.com/rcss-labs/yumdrake/internal/steps/eksaction"
	"github.com/rcss-labs/yumdrake/internal/steps/eventsrule"
	"github.com/rcss-labs/yumdrake/internal/steps/gitcheckout"
	"github.com/rcss-labs/yumdrake/internal/steps/githubworkflow"
	"github.com/rcss-labs/yumdrake/internal/steps/helm"
	"github.com/rcss-labs/yumdrake/internal/steps/httprequest"
	"github.com/rcss-labs/yumdrake/internal/steps/k8s"
	"github.com/rcss-labs/yumdrake/internal/steps/lambdacheck"
	"github.com/rcss-labs/yumdrake/internal/steps/lambdadeploy"
	"github.com/rcss-labs/yumdrake/internal/steps/lambdainvoke"
	"github.com/rcss-labs/yumdrake/internal/steps/logcheck"
	"github.com/rcss-labs/yumdrake/internal/steps/outputguard"
	"github.com/rcss-labs/yumdrake/internal/steps/rdsaction"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/revalidate"
	"github.com/rcss-labs/yumdrake/internal/steps/route53record"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/steps/s3action"
	"github.com/rcss-labs/yumdrake/internal/steps/s3publish"
	"github.com/rcss-labs/yumdrake/internal/steps/snykcheck"
	"github.com/rcss-labs/yumdrake/internal/steps/ssmcommand"
	"github.com/rcss-labs/yumdrake/internal/steps/terraducktel"
	"github.com/rcss-labs/yumdrake/internal/steps/terragrunt"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// Registrar is what RegisterExecutors needs; *runner.Runner satisfies it.
type Registrar interface {
	Register(kind string, e runner.Executor)
}

// lambdaInvokeDeps adds to the deps of lambda-invoke what masks the function's
// answer in the log: the secrets of the run, read with the runner's identity.
func lambdaInvokeDeps(d lambdainvoke.Deps, secrets runcode.SecretsAPI) lambdainvoke.Deps {
	d.Masker = runcode.RunSecretMasker(secrets)
	return d
}

// httpRequestDeps adds to the deps of http-request what it cannot get from the
// plan: the operator's allowance for private addresses (YUMDRAKE_HTTP_REQUEST_ALLOW),
// the reader of the step's own secrets, and the masker of every secret of the
// run, which keeps an answer that echoes a header from being stored as it is.
func httpRequestDeps(d httprequest.Deps, cfg config.Runner, secrets runcode.SecretsAPI) httprequest.Deps {
	d.Network.PrivateAllow = cfg.HTTPRequestAllow
	d.Secrets = secrets
	d.Masker = runcode.RunSecretMasker(secrets)
	return d
}

// ssmCommandDeps adds to the deps of ssm-command what masks the instances'
// output in the log: the secrets of the run, read with the runner's identity.
func ssmCommandDeps(d ssmcommand.Deps, secrets runcode.SecretsAPI) ssmcommand.Deps {
	d.Masker = runcode.RunSecretMasker(secrets)
	return d
}

// sharedSecretRead gives each leg of a guarded action one read of the run's
// secrets, shared by the executor (masking its log) and the guard (checking
// its outputs).
type sharedSecretRead struct{ inner runner.Executor }

func (s sharedSecretRead) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	return s.inner.Execute(runcode.WithSharedSecretRead(ctx), env, task)
}

// guardingRegistrar puts the output guard around every action that has fixed
// outputs (spec.FixedOutputs), so no registration of one can skip it. The
// table decides which: an action added to it is guarded without a change here.
type guardingRegistrar struct {
	Registrar
	secrets outputguard.SecretCheck
}

func (g guardingRegistrar) Register(kind string, e runner.Executor) {
	if len(spec.FixedOutputs(kind, "")) > 0 {
		e = sharedSecretRead{outputguard.Guard(kind, e, g.secrets)}
	}
	g.Registrar.Register(kind, e)
}

// NewApprovalWaiter is the approval.Waiter of the runner: it opens requests in
// step_approvals and polls them, with the runner's own database role. Steps
// that pause for an approval (terraducktel-apply, terragrunt-apply,
// ecr-promote) take it in their Deps (Deps.Approval).
func NewApprovalWaiter(pool *pgxpool.Pool) approval.Waiter {
	return approval.NewDBWaiter(pool)
}

// RegisterExecutors registers the real executors on r, replacing any fakes
// registered earlier under those names: "resolve", "revalidate",
// "copy-config", "ecr-promote", "ecs-deploy", "ecs-restart", "verify", "ecs-shutdown",
// "ecs-resume", "ecs-scale", "ecs-run-task", "log-check", "ec2-action", "ssm-command", "asg-action", "rds-action", "events-rule", "s3-action", "git-checkout", "run-code", "terragrunt-plan", "terragrunt-apply", "helm-diff", "helm-upgrade", "helm-rollback", "helm-uninstall",
// "k8s-job", "k8s-restart", "k8s-scale", "k8s-shutdown", "k8s-resume", "k8s-wait", "k8s-apply", "k8s-cronjob",
// "s3-publish", "cf-invalidation", "cf-origin" (with its generated restore), "github-workflow", "http-request", "terraducktel-apply", "terraducktel-plan", "terraducktel-drift" and "snyk-check". The artifact store is built once and shared
// by the steps that read or write config copies.
func RegisterExecutors(ctx context.Context, log *slog.Logger, cfg config.Runner, pool *pgxpool.Pool, r Registrar) error {
	id, err := newIdentity(ctx, log, cfg, pool)
	if err != nil {
		return err
	}
	// The actions with fixed outputs are registered through guarded: whatever
	// they report is settled like the outputs of a run-code step, and checked
	// against the secrets of the run with the runner's own identity.
	secretCheck := outputguard.SecretCheck(runcode.RunSecretCheck(id.jobSecrets(cfg)))
	r = guardingRegistrar{Registrar: r, secrets: secretCheck}
	copies, err := artifactStore(cfg, id)
	if err != nil {
		return err
	}
	// One client cache for every step that reads GitHub, so an edited connection
	// is noticed by all of them at once.
	githubClient := app.GitHubClients(pool, id.cipher, cfg.GitHubAPIURL, log)
	tdtClients := app.NewTerraDuckTelClients(pool, id.cipher, log)
	deps := resolveDeps(cfg, pool, id, copies, githubClient, tdtClients)
	// One Snyk client, rebuilt when the connection changes; its errors never
	// carry the token. The plan and the legs read findings through it.
	snykClients := app.NewSnykClients(pool, id.cipher, log)
	deps.Snyk = snykClients.Client
	// The steps that pause for an approval put this in their Deps as they are registered below.
	approvals := NewApprovalWaiter(pool)
	r.Register("resolve", resolve.New(deps))
	r.Register("revalidate", revalidate.New(deps))
	r.Register("copy-config", copyconfig.New(copyconfig.Deps{
		AWS:       id.credentials.For,
		Artifacts: copies,
		Options:   cfg.AWS,
	}))
	r.Register("ecs-deploy", ecsdeploy.New(ecsdeploy.Deps{
		AWS:            id.credentials.For,
		Options:        cfg.AWS,
		PollEvery:      cfg.RolloutPoll,
		DefaultTimeout: cfg.RolloutTimeout,
	}))
	serviceDeps := ecsservice.Deps{
		AWS:            id.credentials.For,
		Options:        cfg.AWS,
		PollEvery:      cfg.RolloutPoll,
		DefaultTimeout: cfg.RolloutTimeout,

		VerifyURLDeny: cfg.VerifyURLDeny, VerifyURLAllow: cfg.VerifyURLAllow,
	}
	r.Register("ecs-restart", ecsservice.NewRestart(serviceDeps))
	r.Register("verify", ecsservice.NewVerify(serviceDeps))
	r.Register("ecs-shutdown", ecsservice.NewShutdown(serviceDeps))
	r.Register("ecs-resume", ecsservice.NewResume(serviceDeps))
	r.Register("ecs-scale", ecsservice.NewScale(serviceDeps))
	r.Register("ecs-run-task", ecsruntask.New(ecsruntask.Deps{
		AWS:            id.credentials.For,
		Options:        cfg.AWS,
		PollEvery:      cfg.RolloutPoll,
		DefaultTimeout: cfg.RolloutTimeout,
	}))
	r.Register("log-check", logcheck.New(logcheck.Deps{
		AWS:     id.credentials.For,
		Options: cfg.AWS,
	}))
	r.Register("ec2-action", ec2action.New(ec2action.Deps{
		AWS:            id.credentials.For,
		Options:        cfg.AWS,
		PollEvery:      cfg.RolloutPoll,
		DefaultTimeout: cfg.RolloutTimeout,
	}))
	r.Register("rds-action", rdsaction.New(rdsaction.Deps{
		AWS:       id.credentials.For,
		Options:   cfg.AWS,
		PollEvery: cfg.RolloutPoll,
	}))
	r.Register("ssm-command", ssmcommand.New(ssmCommandDeps(ssmcommand.Deps{
		AWS:       id.credentials.For,
		Options:   cfg.AWS,
		PollEvery: cfg.RolloutPoll,
	}, id.jobSecrets(cfg))))
	r.Register("asg-action", asgaction.New(asgaction.Deps{
		AWS:            id.credentials.For,
		Options:        cfg.AWS,
		PollEvery:      cfg.RolloutPoll,
		DefaultTimeout: cfg.RolloutTimeout,
	}))
	eksDeps := eksaction.Deps{
		AWS:       id.credentials.For,
		Options:   cfg.AWS,
		PollEvery: cfg.RolloutPoll,
		Approvals: approvals,
	}
	r.Register(spec.ActionEKSNodegroup, eksaction.NewNodegroup(eksDeps))
	r.Register(spec.ActionEKSAddon, eksaction.NewAddon(eksDeps))
	r.Register("ecr-promote", ecrpromote.New(ecrpromote.Deps{
		AWS:            id.credentials.For,
		Options:        cfg.AWS,
		MaxBytes:       cfg.PromoteMaxBytes,
		DefaultTimeout: cfg.RolloutTimeout,
		Approvals:      approvals,
		Snyk:           snykClients.Client,
	}))
	r.Register(spec.UseSnykCheck, snykcheck.New(snykcheck.Deps{
		AWS:       id.credentials.For,
		Options:   cfg.AWS,
		Snyk:      snykClients.Client,
		Approvals: approvals,
	}))
	r.Register("events-rule", eventsrule.New(eventsrule.Deps{
		AWS:     id.credentials.For,
		Options: cfg.AWS,
	}))
	files, ok := copies.(artifacts.FileStore)
	if !ok {
		return fmt.Errorf("the artifact store cannot keep files, which s3-publish needs")
	}
	registerGenericSteps(cfg, id, pool, files, githubClient, approvals, r)
	registerTerraDuckTel(r, terraducktelDeps(tdtClients, id.jobSecrets(cfg), approvals))
	return nil
}

// terraducktelDeps are what the terraducktel-* executors need: clients built
// from the stored connections (errors name the connection, never the key),
// the Secrets Manager reader run-code and http-request use, and the approval
// waiter terraducktel-apply pauses on between its plan and its apply.
func terraducktelDeps(clients *app.TerraDuckTelClients, secrets terraducktel.SecretsAPI, approvals approval.Waiter) terraducktel.Deps {
	return terraducktel.Deps{
		Client:   clients.Client,
		Secrets:  secrets,
		Approval: approvals,
	}
}

func registerTerraDuckTel(r Registrar, deps terraducktel.Deps) {
	r.Register(spec.UseTerraDuckTelApply, terraducktel.NewApply(deps))
	r.Register(spec.UseTerraDuckTelPlan, terraducktel.NewPlan(deps))
	r.Register(spec.UseTerraDuckTelDrift, terraducktel.NewDrift(deps))
}

// registerGenericSteps registers the actions of frontend jobs: s3-action,
// git-checkout,
// run-code, s3-publish, cf-invalidation and cf-origin.
func registerGenericSteps(cfg config.Runner, id identity, pool *pgxpool.Pool, copies artifacts.FileStore, githubClient func(ctx context.Context, owner string) (*github.Client, error), approvals approval.Waiter, r Registrar) {
	clientOf := func(c aws.Config) workspace.S3 {
		return s3.NewFromConfig(c, func(o *s3.Options) { o.UsePathStyle = cfg.AWS.UsePathStyleS3() })
	}
	r.Register("s3-action", s3action.New(s3action.Deps{
		AWS:     id.credentials.For,
		S3:      clientOf,
		Options: cfg.AWS,
		Workspace: s3action.WorkspaceDeps{
			Client: clientOf(id.awsConfig), Bucket: cfg.Workspace.Bucket, Prefix: cfg.Workspace.Prefix,
			Limits: workspace.Limits{MaxUnpackedBytes: cfg.Workspace.MaxUnpackedBytes, MaxEntries: cfg.Workspace.MaxEntries},
		},
	}))
	// git-checkout reads repository archives with the runner's own copy of the
	// GitHub connection of the owner (purpose github-connection is shared with
	// the runner, and the runner's database role may read github_connections);
	// it is read-only and the workspace is the only thing it writes.
	r.Register("git-checkout", gitcheckout.New(gitcheckout.Deps{
		GitHub: func(ctx context.Context, owner string) (gitcheckout.Source, error) {
			client, err := githubClient(ctx, owner)
			if err != nil {
				return nil, err // a fixed message that names the owner and never a credential
			}
			return client, nil
		},
		Workspace: gitcheckout.WorkspaceDeps{
			Client: clientOf(id.awsConfig), Bucket: cfg.Workspace.Bucket, Prefix: cfg.Workspace.Prefix,
			Limits: workspace.Limits{MaxUnpackedBytes: cfg.Workspace.MaxUnpackedBytes, MaxEntries: cfg.Workspace.MaxEntries},
		},
	}))
	// github-workflow starts and follows a workflow run through the same
	// connection. Its start request is sent once and never repeated.
	r.Register("github-workflow", githubworkflow.New(githubworkflow.Deps{
		GitHub: func(ctx context.Context, owner string) (githubworkflow.Client, error) {
			client, err := githubClient(ctx, owner)
			if err != nil {
				return nil, err // a fixed message that names the owner and never a credential
			}
			return client, nil
		},
		PollEvery: cfg.RolloutPoll,
	}))
	// run-code and the Terragrunt steps start their tasks with the same
	// dependencies, so they never drift apart.
	runCodeDeps := runcode.Deps{
		Config:  cfg.RunCode,
		ECS:     runcode.NewECS(id.awsConfig),
		Logs:    runcode.NewLogs(id.awsConfig),
		Secrets: runcode.NewSecrets(id.awsConfig),
		Presign: runcode.NewPresigner(id.awsConfig, cfg.AWS, cfg.RunCode.PresignEndpoint),
		Store:   runcode.NewStore(id.awsConfig, cfg.AWS),
		Workspace: runcode.WorkspaceDeps{
			Bucket: cfg.Workspace.Bucket, Prefix: cfg.Workspace.Prefix,
			Limits: workspace.Limits{MaxUnpackedBytes: cfg.Workspace.MaxUnpackedBytes, MaxEntries: cfg.Workspace.MaxEntries},
		},
		Inventory:      inventoryOf(pool),
		SecretsAccount: cfg.JobSecretsAccount,
		Region:         id.awsConfig.Region,
		AWS:            id.credentials.For,
		PollEvery:      cfg.RolloutPoll,
	}
	r.Register("run-code", runcode.New(runCodeDeps))
	terragruntDeps := terragrunt.Deps{
		Tasks: runcode.NewTasks(runCodeDeps), Approvals: approvals, Cipher: id.cipher,
		Store: runCodeDeps.Store, Workspace: runCodeDeps.Workspace, PollEvery: cfg.RolloutPoll,
	}
	r.Register(spec.ActionTerragruntPlan, terragrunt.NewPlan(terragruntDeps))
	r.Register(spec.ActionTerragruntApply, terragrunt.NewApply(terragruntDeps))
	// The helm steps share run-code's task machinery too; a private chart
	// repository's password is read and decrypted only when a leg needs it.
	helmDeps := helm.Deps{
		Tasks: runcode.NewTasks(runCodeDeps), Approvals: approvals, Cipher: id.cipher,
		Repository: func(ctx context.Context, name string) (store.HelmRepository, []byte, error) {
			return store.HelmRepositoryByName(ctx, pool, name)
		},
		Store: runCodeDeps.Store, Workspace: runCodeDeps.Workspace, PollEvery: cfg.RolloutPoll,
	}
	r.Register(spec.ActionHelmDiff, helm.NewDiff(helmDeps))
	r.Register(spec.ActionHelmUpgrade, helm.NewUpgrade(helmDeps))
	r.Register(spec.ActionHelmRollback, helm.NewRollback(helmDeps))
	r.Register(spec.ActionHelmUninstall, helm.NewUninstall(helmDeps))
	// The k8s steps share run-code's task machinery the same way; they need no chart repository or cipher.
	k8sDeps := k8s.Deps{
		Tasks: runcode.NewTasks(runCodeDeps), Approvals: approvals,
		Store: runCodeDeps.Store, Workspace: runCodeDeps.Workspace, PollEvery: cfg.RolloutPoll,
	}
	for _, use := range spec.K8sActions {
		r.Register(use, k8s.New(k8sDeps, use))
	}
	workspaceDeps := s3publish.WorkspaceDeps{
		Client: clientOf(id.awsConfig), Bucket: cfg.Workspace.Bucket, Prefix: cfg.Workspace.Prefix,
		Limits: workspace.Limits{MaxUnpackedBytes: cfg.Workspace.MaxUnpackedBytes, MaxEntries: cfg.Workspace.MaxEntries},
	}
	publishDeps := s3publish.Deps{
		AWS:       id.credentials.For,
		S3:        clientOf,
		Options:   cfg.AWS,
		Workspace: workspaceDeps,
		Artifacts: copies,
		TempDir:   cfg.TempDir,
	}
	r.Register("s3-publish", s3publish.New(publishDeps))
	lambdaDeps := lambdadeploy.Deps{
		AWS:     id.credentials.For,
		S3:      clientOf,
		Options: cfg.AWS,
		Workspace: lambdadeploy.WorkspaceDeps{
			Client: workspaceDeps.Client, Bucket: workspaceDeps.Bucket, Prefix: workspaceDeps.Prefix, Limits: workspaceDeps.Limits,
		},
		PollEvery:      cfg.RolloutPoll,
		DefaultTimeout: cfg.RolloutTimeout,
		Approvals:      approvals,
	}
	r.Register("lambda-deploy", lambdadeploy.New(lambdaDeps))
	r.Register(spec.ActionLambdaAlias, lambdadeploy.NewAlias(lambdaDeps))
	r.Register(spec.ActionLambdaShift, lambdadeploy.NewShift(lambdaDeps))
	r.Register(spec.ActionLambdaCheck, lambdacheck.New(lambdacheck.Deps{AWS: id.credentials.For, Options: cfg.AWS}))
	r.Register("lambda-invoke", lambdainvoke.New(lambdaInvokeDeps(lambdainvoke.Deps{AWS: id.credentials.For, Options: cfg.AWS, PollEvery: cfg.RolloutPoll}, id.jobSecrets(cfg))))
	r.Register("http-request", httprequest.New(httpRequestDeps(httprequest.Deps{}, cfg, id.jobSecrets(cfg))))
	// restore-lambda is generated by a restore run; no job file can name it.
	r.Register(engine.RestoreLambdaUse, lambdadeploy.NewRestore(lambdaDeps))
	// restore-publish is generated by a restore run; no job file can name it.
	r.Register(engine.RestorePublishUse, s3publish.NewRestore(publishDeps))
	r.Register("cf-invalidation", cfinvalidation.New(cfinvalidation.Deps{
		AWS:            id.credentials.For,
		Options:        cfg.AWS,
		PollEvery:      cfg.RolloutPoll,
		DefaultTimeout: cfg.RolloutTimeout,
	}))
	// The wait for a deployed distribution is the step's own timeout (default 20m), not the rollout's.
	originDeps := cforigin.Deps{AWS: id.credentials.For, Options: cfg.AWS, PollEvery: cfg.RolloutPoll}
	r.Register("cf-origin", cforigin.New(originDeps))
	// restore-cf-origin is generated by a restore run; no job file can name it.
	r.Register(engine.RestoreCFOriginUse, cforigin.NewRestore(originDeps))
	// The wait for Route 53 to apply a change is the step's own timeout (default 5m), not the rollout's.
	recordDeps := route53record.Deps{AWS: id.credentials.For, Options: cfg.AWS, PollEvery: cfg.RolloutPoll}
	r.Register("route53-record", route53record.New(recordDeps))
	// restore-route53-record is generated by a restore run; no job file can name it.
	r.Register(engine.RestoreRoute53RecordUse, route53record.NewRestore(recordDeps))
}

// identity is what the runner's real executors are built from: the runner's
// own AWS identity, the secret cipher and the provider of deployment
// credentials.
type identity struct {
	awsConfig   aws.Config
	cipher      secrets.Cipher
	credentials *deploy.Provider
}

// jobSecrets reads the value of a job secret, only to mask or compare it, with
// the identity of the account the secret is in: the runner's own when the ARN
// is in its own account (YUMDRAKE_SECRETS_ACCOUNT), the deployment role of that
// account otherwise (a job secret may live in an environment's account).
func (id identity) jobSecrets(cfg config.Runner) runcode.SecretsAPI {
	return runcode.NewAccountSecrets(runcode.NewSecrets(id.awsConfig), cfg.JobSecretsAccount, id.credentials.For, nil)
}

// newIdentity builds the provider of deployment credentials from the
// runner's own AWS identity. Only the runner binary imports internal/awsx/deploy
// (internal/awsx/boundary_test.go). Nothing is resolved here, so a runner
// without AWS credentials still starts; a missing KMS region does fail it, as
// it fails the orchestrator, because the secret cipher cannot work.
func newIdentity(ctx context.Context, log *slog.Logger, cfg config.Runner, pool *pgxpool.Pool) (identity, error) {
	awsConfig, err := awsx.BaseConfig(ctx, cfg.AWS)
	if err != nil {
		if cfg.SecretsMode == "kms" {
			return identity{}, err
		}
		log.Warn("the default AWS configuration could not be loaded; deploying to AWS accounts will fail", "error", err.Error())
	}
	cipher, err := app.NewCipher(secrets.ServiceRunner, cfg.Common, awsConfig)
	if err != nil {
		return identity{}, err
	}
	return identity{
		awsConfig:   awsConfig,
		cipher:      cipher,
		credentials: deploy.New(pool, cipher, awsConfig, cfg.AWS).WithLogger(log),
	}, nil
}

// resolveDeps wires the resolve and revalidate executors. It reads the run's own
// inventory snapshot (not the active one), uses the deployment credentials of
// the run's account for ECS, ECR and S3, GitHub through the stored connections,
// and writes config copies to the shared artifact store.
func resolveDeps(cfg config.Runner, pool *pgxpool.Pool, id identity, copies artifacts.Store, githubClient func(ctx context.Context, owner string) (*github.Client, error), tdtClients *app.TerraDuckTelClients) resolve.Deps {
	missing := cfg.RunCode.Missing()
	if id.awsConfig.Region == "" {
		missing = append(missing, "AWS_REGION")
	}
	return resolve.Deps{
		AWS:             id.credentials.For,
		WorkspaceBucket: cfg.Workspace.Bucket,
		RunCodeMissing:  missing,
		TerragruntSettings: func(ctx context.Context) (store.TerragruntSettings, error) {
			return store.LoadTerragruntSettings(ctx, pool)
		},
		HelmSettings: func(ctx context.Context) (store.HelmSettings, error) {
			return store.LoadHelmSettings(ctx, pool)
		},
		HelmRepositories: func(ctx context.Context) ([]store.HelmRepository, error) {
			return store.ListHelmRepositories(ctx, pool)
		},
		SecretByName: func(ctx context.Context, name string) (store.Secret, error) {
			return store.SecretByName(ctx, pool, name)
		},
		SecretsAccount: cfg.JobSecretsAccount,
		SecretsPrefix:  cfg.JobSecretsPrefix,

		HTTPRequestAllow: cfg.HTTPRequestAllow,
		GitHub: func(ctx context.Context, owner string) (resolve.Source, error) {
			client, err := githubClient(ctx, owner)
			if err != nil {
				return nil, err // a fixed message that names the owner and never a credential
			}
			return client, nil
		},
		// The plan-time checks of the terraducktel-* steps; the client is cached
		// per connection version and its errors never carry the key.
		TerraDuckTel: func(ctx context.Context, connection string) (resolve.TerraDuckTelPlanner, store.TerraDuckTelConnection, error) {
			client, stored, err := tdtClients.Connection(ctx, connection)
			if err != nil {
				return nil, store.TerraDuckTelConnection{}, err
			}
			return client, stored, nil
		},
		Artifacts: copies,
		Inventory: inventoryOf(pool),
		SourceRun: func(ctx context.Context, runID int64) (store.Run, error) { return store.GetRun(ctx, pool, runID) },
		RestoreScopes: func(ctx context.Context, runID int64) (engine.RestoreScopes, error) {
			return engine.LoadRestoreScopes(ctx, pool, runID)
		},
		Options:         cfg.AWS,
		PromoteMaxBytes: cfg.PromoteMaxBytes,
	}
}

// inventoryOf reads the inventory snapshot a run was planned against by id.
func inventoryOf(pool *pgxpool.Pool) func(ctx context.Context, snapshotID int64) (spec.Inventory, error) {
	return func(ctx context.Context, snapshotID int64) (spec.Inventory, error) {
		snapshot, err := store.SnapshotByID(ctx, pool, snapshotID)
		if err != nil {
			return spec.Inventory{}, err
		}
		var inventory spec.Inventory
		if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
			return spec.Inventory{}, fmt.Errorf("inventory snapshot %d does not decode: %w", snapshotID, err)
		}
		return inventory, nil
	}
}

// artifactStore builds the store of config copies, shared by resolve,
// revalidate and copy-config: the S3 bucket with the runner's own identity, or
// encrypted files in the directory. The configuration requires exactly one.
func artifactStore(cfg config.Runner, id identity) (artifacts.Store, error) {
	if cfg.ArtifactDir != "" {
		return artifacts.NewDir(cfg.ArtifactDir, id.cipher)
	}
	client := s3.NewFromConfig(id.awsConfig, func(o *s3.Options) { o.UsePathStyle = cfg.AWS.UsePathStyleS3() })
	return artifacts.NewS3(client, cfg.ArtifactBucket, cfg.ArtifactKMSKeyID), nil
}
