package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/jackc/pgx/v5/pgxpool"
	valkey "github.com/valkey-io/valkey-go"

	"github.com/rcss-labs/yumdrake/internal/api"
	"github.com/rcss-labs/yumdrake/internal/assistantprices"
	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/awsx/discovery"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/digest"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/health"
	"github.com/rcss-labs/yumdrake/internal/logs"
	"github.com/rcss-labs/yumdrake/internal/metrics"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/safenet"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
	yumsync "github.com/rcss-labs/yumdrake/internal/sync"
	"github.com/rcss-labs/yumdrake/internal/versions"
	"github.com/rcss-labs/yumdrake/internal/wake"
	"github.com/rcss-labs/yumdrake/internal/webui"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// digestEvery is how often the orchestrator looks for weekly digests that are due.
const digestEvery = time.Minute

// OrchestratorServiceName is the name the orchestrator logs under.
const OrchestratorServiceName = "yumdrake-orchestrator"

// metricsOutput is where the metrics emitter writes its lines. Standard output
// is where the service's own JSON log goes too, so CloudWatch Logs gets both
// from one stream and picks out the lines that carry the "_aws" directive.
var metricsOutput io.Writer = os.Stdout

// NewOrchestratorService describes the orchestrator for Run: the shared
// start-up with the schema migration (when cfg.MigrateOnStart is set) and the
// orchestrator's own parts. cmd/orchestrator and the end-to-end tests both
// start it this way.
func NewOrchestratorService(cfg config.Orchestrator) Service {
	return Service{
		Name:   OrchestratorServiceName,
		Common: cfg.Common,
		Addr:   cfg.HTTPAddr,
		Extend: OrchestratorExtension(cfg),
		Web:    webui.Handler(),
		Fields: []any{"migrate_on_start", cfg.MigrateOnStart, "migrate_timeout", cfg.MigrateTimeout.String()},
		Prepare: func(ctx context.Context, log *slog.Logger, pool *pgxpool.Pool) error {
			if cfg.MigrateOnStart {
				if err := migrateOnStart(ctx, log, cfg); err != nil {
					return err
				}
			}
			return RequireServiceRole(ctx, log, pool, cfg.Env, "orchestrator")
		},
	}
}

// migrateOnStart applies the migrations with the owner connection when one is
// configured (YUMDRAKE_MIGRATE_DATABASE_URL and its password), else with the
// service connection, which works only in dev where that is the owner.
func migrateOnStart(ctx context.Context, log *slog.Logger, cfg config.Orchestrator) error {
	url := cfg.DatabaseURL
	if cfg.MigrateDatabaseURL != "" {
		var err error
		if url, err = db.WithPassword(cfg.MigrateDatabaseURL, cfg.MigrateDatabasePassword); err != nil {
			return err
		}
	}
	log.Info("applying migrations")
	migrateCtx, cancel := context.WithTimeout(ctx, cfg.MigrateTimeout)
	defer cancel()
	return db.Migrate(migrateCtx, url)
}

// OrchestratorExtension wires the orchestrator's own parts into Run: the
// secret cipher, the sync engine with its polling loop, the run engine's loop
// (woken through Valkey, with a timer as fallback) and the /api/v1 API with
// its sessions. Without an inventory source the loop finds nothing to do.
func OrchestratorExtension(cfg config.Orchestrator) func(context.Context, *slog.Logger, *pgxpool.Pool, valkey.Client) (Extension, error) {
	return func(ctx context.Context, log *slog.Logger, pool *pgxpool.Pool, client valkey.Client) (Extension, error) {
		awsConfig, err := awsx.BaseConfig(ctx, cfg.AWS)
		if err != nil {
			if cfg.SecretsMode == "kms" || cfg.LogBucket != "" || cfg.AuditStream.S3Bucket != "" || cfg.AuditStream.CloudWatchLogGroup != "" {
				return Extension{}, err
			}
			// Without KMS the AWS configuration is only for discovery (the connection test).
			log.Warn("the default AWS configuration could not be loaded; testing AWS accounts will fail", "error", err.Error())
		}
		cipher, err := NewCipher(secrets.ServiceOrchestrator, cfg.Common, awsConfig)
		if err != nil {
			return Extension{}, err
		}
		// Valkey records that decide who someone is are authenticated with a key
		// only the orchestrator has. The random instance key kept sealed in
		// Postgres works in both secrets modes (local keys and KMS) and is not
		// the Valkey password, which the runner and Valkey's operators know.
		secret, err := auth.LoadRelayKey(ctx, pool, cipher)
		if err != nil {
			return Extension{}, fmt.Errorf("session record key: %w", err)
		}
		recordKey, err := session.DeriveRecordKey(secret)
		if err != nil {
			return Extension{}, fmt.Errorf("session record key: %w", err)
		}
		sources := newGitHubSources(pool, cipher, cfg.GitHubAPIURL, log)
		syncEngine := yumsync.NewEngine(pool, sources.For, log, time.Now)
		bus := wake.New(client, log, wake.WithKeyPrefix(cfg.ValkeyKeyPrefix))
		// The version lists the Run form shows are also what new-version triggers
		// watch, so the API and the engine share one service (and its cache).
		discoveryProvider := discovery.New(pool, cipher, awsConfig, cfg.AWS).WithLogger(log)
		githubBranches := func(ctx context.Context, owner string) (versions.Branches, error) {
			client, err := sources.client(ctx, owner)
			if err != nil {
				return nil, err // a fixed message that names the owner and never a credential
			}
			return client, nil
		}
		githubCommits := func(ctx context.Context, owner string) (api.CommitLister, error) {
			client, err := sources.client(ctx, owner)
			if err != nil {
				return nil, err // a fixed message that names the owner and never a credential
			}
			return client, nil
		}
		versionService := versions.New(versions.Config{
			Discovery: discoveryProvider, Valkey: client, KeyPrefix: cfg.ValkeyKeyPrefix, AWS: cfg.AWS, GitHub: githubBranches})
		// Spans: the exporter exists only when traces are enabled. The run's root
		// span is built from the engine's run-final hook, before the cleanup: the cleanup
		// can take minutes and shutdown waits for the span only a few seconds.
		instance, _ := os.Hostname()
		tracer, tracerLoops, tracerShutdown := NewTracer(cfg.Traces, OrchestratorServiceName, instance, log)
		onRunFinal := workspaceCleanup(awsConfig, cfg.Common, log)
		finals := &runFinalsInFlight{}
		if tracer.Enabled() {
			onRunFinal = chainRunFinal(finals.track(traceRunFinal(pool, tracer, log)), onRunFinal)
		}
		runEngine := engine.New(engine.Deps{
			Versions:   versionService,
			DB:         pool,
			Limits:     engine.Limits{PerEnvironment: cfg.LimitPerEnvironment, PerAccount: cfg.LimitPerAccount},
			Quotas:     engine.RunQuotas{PerUser: cfg.OpenRunsPerUser, PerEnvironment: cfg.OpenRunsPerEnvironment},
			Log:        log,
			Publisher:  bus,
			AWS:        cfg.AWS,
			PublicURL:  cfg.PublicURL,
			OnRunFinal: onRunFinal,
			// The Deployments and Restores metrics go out only through the EMF output.
			MarkerMetric: cfg.Metrics.EMF,
		})
		// Archived legs are read back from the bucket or directory they were written to.
		var archive logs.Archive
		var archiver *logs.Archiver
		switch {
		case cfg.LogBucket != "":
			// Yumdrake's own account and identity, not a connected account's.
			archive = logs.NewS3Archive(s3.NewFromConfig(awsConfig, func(o *s3.Options) { o.UsePathStyle = cfg.AWS.UsePathStyleS3() }), cfg.LogBucket)
		case cfg.LogArchiveDir != "":
			if archive, err = logs.NewDirArchive(cfg.LogArchiveDir, cipher); err != nil {
				return Extension{}, fmt.Errorf("log archive: %w", err)
			}
		}
		if archive != nil {
			archiver = logs.NewArchiver(pool, archive, cfg.LogArchiveAfter, nil, log).WithRetention(cfg.LogArchiveRetention)
		}
		slack := notify.NewSlack(cfg.SlackAPIURL, nil)
		// Yumdrake's own identity reads the secrets that sign a webhook and hold a Coralogix, Grafana or Datadog key.
		jobSecret := notify.NewSecretSource(func(ctx context.Context, name string) (store.Secret, error) {
			return store.SecretByName(ctx, pool, name)
		}, secretsmanager.NewFromConfig(awsConfig), cfg.JobSecretsAccount, cfg.JobSecretsPrefix)
		sender := notify.NewSender(pool, slack, notify.SlackTokenSource(pool, cipher), time.Now, log).WithWebhooks(&notify.Webhooks{
			// The address rules of verify, and private networks refused unless the operator lets them in.
			Network: safenet.Network{RefusePrivate: true, PrivateAllow: cfg.WebhookAllow},
			Secret:  jobSecret,
		}).WithMarkers(markerSinks(cfg, discoveryProvider, jobSecret))
		// The assistant is wired only when its URL is set; otherwise Deps.Assistant stays nil.
		var assistant assistantproxy.Client
		// summariser stays a nil interface when the assistant is not configured
		// (a nil *HTTPClient in the interface would not be nil).
		var summariser assistantproxy.Summariser
		if cfg.AssistantURL != "" {
			assistantURL, err := url.Parse(cfg.AssistantURL)
			if err != nil {
				return Extension{}, fmt.Errorf("assistant URL: %w", err)
			}
			client, err := assistantproxy.New(cfg.AssistantURL, cfg.AssistantSharedKey.Reveal(), nil)
			if err != nil {
				return Extension{}, fmt.Errorf("assistant: %w", err)
			}
			assistant = client
			summariser = client
			log.Info("assistant enabled", "host", assistantURL.Host)
		}
		handler := api.New(api.Deps{
			Pool:                   pool,
			Engine:                 syncEngine,
			Cipher:                 cipher,
			Slack:                  slack,
			Log:                    log,
			OnConnectionChanged:    sources.Forget,
			TerraDuckTelProbe:      TerraDuckTelProbe,
			SnykProbe:              SnykProbe,
			Sessions:               session.NewManager(client, time.Now, recordKey, session.WithKeyPrefix(cfg.ValkeyKeyPrefix)),
			Valkey:                 client,
			KeyPrefix:              cfg.ValkeyKeyPrefix,
			PublicURL:              cfg.PublicURL,
			Runs:                   runEngine,
			Logs:                   logs.NewReader(pool, archive),
			Wake:                   bus,
			TokenSSOMaxAge:         cfg.TokenSSOMaxAge,
			RunnerGoneAfter:        cfg.RunnerGoneAfter,
			TrustedProxies:         cfg.TrustedProxies,
			MaxEventStreams:        cfg.MaxEventStreams,
			MaxEventStreamsPerUser: cfg.MaxEventStreamsPerUser,
			AWSConfig:              awsConfig,
			AWSOptions:             cfg.AWS,
			SecretsAccount:         cfg.JobSecretsAccount,
			SecretsPrefix:          cfg.JobSecretsPrefix,
			Discovery:              discoveryProvider,
			WebhookSecrets:         secretsmanager.NewFromConfig(awsConfig),
			Versions:               versionService,
			GitHubBranches:         githubBranches,
			GitHubCommits:          githubCommits,
			Assistant:              assistant,
			AssistantAllowFake:     cfg.AssistantAllowFake,
		})
		// The queue is used only for Sweep, which compares against the database
		// clock (nil) and does not need a lease length.
		sweepQueue := queue.New(pool, 0, nil)
		engineStopped := make(chan struct{})
		background := []func(context.Context){func(ctx context.Context) {
			log.Info("sync loop started", "interval", cfg.SyncInterval.String(), "github_api_url", cfg.GitHubAPIURL)
			syncEngine.Run(ctx, cfg.SyncInterval)
			log.Info("sync loop stopped")
		}, func(ctx context.Context) {
			defer close(engineStopped)
			log.Info("engine loop started", "sweep_interval", cfg.SweepInterval.String())
			runEngine.Loop(ctx, bus.Subscribe(ctx, wake.TopicRuns), cfg.SweepInterval, sweepQueue)
			log.Info("engine loop stopped")
		}, func(ctx context.Context) {
			log.Info("notification sender started", "interval", cfg.NotifyInterval.String(), "slack_api_url", cfg.SlackAPIURL)
			sender.Run(ctx, cfg.NotifyInterval)
			log.Info("notification sender stopped")
		}}
		// AWS throttling this service saw (discovery, versions) feeds the AWSThrottles metric.
		background = append(background, func(ctx context.Context) {
			metrics.RunThrottleRecorder(ctx, pool, awsx.TakeThrottles, metrics.ThrottleRecordInterval, log)
		})
		background = append(background, func(ctx context.Context) {
			auditStreamService(cfg, awsConfig, pool, log).Run(ctx, cfg.AuditStream.Interval)
		})
		background = append(background, func(ctx context.Context) {
			log.Info("secret reminders started", "interval", secretRemindersEvery.String())
			secretRemindersLoop(ctx, pool, cfg.PublicURL, log)
			log.Info("secret reminders stopped")
		})
		if archiver != nil {
			background = append(background, func(ctx context.Context) {
				log.Info("log archive loop started", "interval", cfg.LogArchiveInterval.String(), "after", cfg.LogArchiveAfter.String())
				archiveLoop(ctx, archiver, cfg.LogArchiveInterval, log)
				log.Info("log archive loop stopped")
			})
		}
		background = append(background, func(ctx context.Context) {
			log.Info("weekly digest loop started", "interval", digestEvery.String())
			(&digest.Service{Pool: pool, Assistant: summariser, PublicURL: cfg.PublicURL, Now: time.Now, Log: log}).Run(ctx, digestEvery)
			log.Info("weekly digest loop stopped")
		})
		if assistant != nil {
			background = append(background, func(ctx context.Context) {
				log.Info("assistant sweep started", "interval", assistantSweepEvery.String())
				assistantSweepLoop(ctx, pool, log)
				log.Info("assistant sweep stopped")
			})
			background = append(background, func(ctx context.Context) {
				log.Info("assistant price refresh started", "interval", assistantPricesEvery.String())
				(&assistantprices.Refresher{Pool: pool, Pricer: assistantprices.PricerOf(assistant), Now: time.Now, Log: log}).Run(ctx, assistantPricesEvery)
				log.Info("assistant price refresh stopped")
			})
		}
		if cfg.Metrics.EMF {
			emitter := metrics.NewEmitter(pool, metricsOutput, metrics.Namespace, cfg.MetricsDimensions, cfg.MetricsInterval, log)
			background = append(background, func(ctx context.Context) {
				log.Info("metrics emitter started", "interval", cfg.MetricsInterval.String())
				emitter.Run(ctx)
				log.Info("metrics emitter stopped")
			})
		}
		if tracer.Enabled() {
			background = append(background, tracerLoops...)
			// The last spans are sent only after the engine loop and the run-final
			// span steps of the run-final hooks have stopped (not their cleanup), and within TracerShutdownTimeout.
			background = append(background, func(ctx context.Context) {
				<-ctx.Done()
				deadline, cancel := context.WithTimeout(context.Background(), TracerShutdownTimeout)
				defer cancel()
				select {
				case <-engineStopped:
				case <-deadline.Done():
				}
				finals.wait(deadline)
				tracerShutdown(deadline)
			})
		}
		var servers []Server
		if server, ok := metricsServer(cfg, pool, log); ok {
			servers = append(servers, server)
		}
		return Extension{
			Handlers:   map[string]http.Handler{"/api/v1/": handler, "/saml/": handler},
			Background: background,
			Health:     []health.Option{health.WithDetail("notifications", notificationStats(pool))},
			Servers:    servers,
		}, nil
	}
}

// NewCipher builds the secret cipher of one service (secrets.ServiceOrchestrator
// or secrets.ServiceRunner) in the configured mode. KMS needs a region (from
// the default AWS chain, for example AWS_REGION) and, when it is used,
// credentials. Local mode gives each service only its own keys. The error
// never carries key material.
func NewCipher(service string, cfg config.Common, awsConfig aws.Config) (secrets.Cipher, error) {
	if cfg.SecretsMode == "kms" {
		if awsConfig.Region == "" {
			return nil, errors.New("secret cipher: kms mode needs an AWS region (set AWS_REGION)")
		}
		return secrets.NewKMS(kms.NewFromConfig(awsConfig), cfg.KMSKeyID), nil
	}
	cipher, err := secrets.NewLocalFor(service, secrets.LocalKeys{
		Orchestrator: []byte(cfg.LocalSecretKey.Reveal()),
		Shared:       []byte(cfg.LocalSharedSecretKey.Reveal()),
		Runner:       []byte(cfg.LocalRunnerSecretKey.Reveal()),
		DeployPublic: []byte(cfg.LocalDeployPublicKey.Reveal()),
	})
	if err != nil {
		return nil, fmt.Errorf("secret cipher: %w", err)
	}
	return cipher, nil
}

// notificationStats reports the Slack outbox for /readyz: how many messages
// are pending and failed, when the oldest pending one was created (null when
// none is) and whether Slack refused the stored token.
func notificationStats(pool *pgxpool.Pool) func(context.Context) (any, error) {
	return func(ctx context.Context) (any, error) {
		pending, failed, oldest, err := store.NotificationStats(ctx, pool)
		if err != nil {
			return nil, err
		}
		slackStatus, err := notify.LoadSlackStatus(ctx, pool)
		if err != nil {
			return nil, err
		}
		var oldestAt *time.Time
		if oldest != nil {
			at := oldest.UTC()
			oldestAt = &at
		}
		return struct {
			Pending         int        `json:"pending"`
			Failed          int        `json:"failed"`
			OldestPendingAt *time.Time `json:"oldest_pending_at"`
			TokenInvalid    bool       `json:"token_invalid"`
		}{pending, failed, oldestAt, slackStatus.InvalidSince != nil}, nil
	}
}

// settledLegArchiver is what archiveLoop drives; *logs.Archiver satisfies it.
type settledLegArchiver interface {
	ArchiveSettledLegs(ctx context.Context) (int, error)
	PruneExpired(ctx context.Context) (int, error)
}

// archiveLoop archives settled legs every interval until ctx ends. A failed
// round is logged and the next one tries again: archiving never takes the
// orchestrator down.
func archiveLoop(ctx context.Context, archiver settledLegArchiver, every time.Duration, log *slog.Logger) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if n, err := archiver.ArchiveSettledLegs(ctx); err != nil && ctx.Err() == nil {
			log.Error("log archive round failed", "error", err.Error())
		} else if n > 0 {
			log.Info("archived settled legs", "legs", n)
		}
		if n, err := archiver.PruneExpired(ctx); err != nil && ctx.Err() == nil {
			log.Error("log archive retention round failed", "error", err.Error())
		} else if n > 0 {
			log.Info("deleted expired log archives", "archives", n)
		}
	}
}

// workspaceCleanup returns the engine's hook that deletes a run's workspace when
// the run reaches a final state, or nil when no workspace bucket is configured.
// It is best effort: a failure is logged and the bucket's lifecycle rule (see the
// configuration guide) is the backstop. It uses Yumdrake's own identity.
func workspaceCleanup(awsConfig aws.Config, cfg config.Common, log *slog.Logger) func(context.Context, int64) {
	if !cfg.Workspace.Configured() {
		return nil
	}
	client := s3.NewFromConfig(awsConfig, func(o *s3.Options) { o.UsePathStyle = cfg.AWS.UsePathStyleS3() })
	return func(ctx context.Context, runID int64) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		deleted, err := workspace.DeleteRun(ctx, client, cfg.Workspace.Bucket, cfg.Workspace.Prefix, runID)
		switch {
		case err != nil:
			log.Warn("could not delete the workspace of a finished run", "run", runID, "deleted", deleted, "error", err.Error())
		case deleted > 0:
			log.Info("deleted the workspace of a finished run", "run", runID, "objects", deleted)
		}
	}
}

// markerSessionName is the session the dashboard markers sign in to an
// environment's account with.
const markerSessionName = "yumdrake-orchestrator-markers"

// markerSinks are the targets deploy markers are sent to: the metric only
// when the EMF output is on; dashboards through the discovery credentials of
// the environment's account (dashboards are global, so us-east-1 serves
// them); Coralogix, Grafana and Datadog with the key a job's stored secret holds.
func markerSinks(cfg config.Orchestrator, accounts *discovery.Provider, secret func(context.Context, string) (string, error)) map[string]notify.MarkerSink {
	sinks := map[string]notify.MarkerSink{
		notify.MarkerTargetDashboard: notify.DashboardSink{Clients: func(ctx context.Context, account string) (notify.DashboardAPI, error) {
			awsConfig, err := accounts.For(ctx, account, "us-east-1", markerSessionName)
			if err != nil {
				return nil, err
			}
			return cloudwatch.NewFromConfig(awsConfig), nil
		}},
		notify.MarkerTargetCoralogix: notify.CoralogixSink{Secret: secret},
		// A Grafana address is written by people: the webhook address rules apply.
		notify.MarkerTargetGrafana: notify.GrafanaSink{Secret: secret, Network: safenet.Network{RefusePrivate: true, PrivateAllow: cfg.WebhookAllow}},
		notify.MarkerTargetDatadog: notify.DatadogSink{Secret: secret},
	}
	if cfg.Metrics.EMF {
		sinks[notify.MarkerTargetMetric] = notify.MetricSink{Out: metricsOutput, Namespace: metrics.Namespace, Dims: cfg.MetricsDimensions}
	}
	return sinks
}
