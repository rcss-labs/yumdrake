// Command runner is the Yumdrake worker service. It never migrates the schema.
package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	valkey "github.com/valkey-io/valkey-go"

	"github.com/rcss-labs/yumdrake/internal/app"
	"github.com/rcss-labs/yumdrake/internal/artifacts"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/logs"
	"github.com/rcss-labs/yumdrake/internal/metrics"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/runnerapp"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/steps/fake"
	"github.com/rcss-labs/yumdrake/internal/version"
	"github.com/rcss-labs/yumdrake/internal/wake"
)

const (
	serviceName       = "yumdrake-runner"
	healthAddrVar     = "YUMDRAKE_HEALTH_ADDR"
	defaultHealthAddr = "127.0.0.1:8081"

	// The log writer stores a leg's lines every logFlushEvery or whenever
	// logMaxBatch of them are waiting.
	logFlushEvery   = 500 * time.Millisecond
	logMaxBatch     = 100
	logCloseTimeout = 10 * time.Second

	// artifactSweepInterval is how often config copies past their retention are deleted.
	artifactSweepInterval = time.Hour
)

var _ runner.LineSink = (*logs.Writer)(nil)

func main() {
	ctx, stop := app.SignalContext(context.Background())
	code := run(ctx, os.Args, os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run executes the subcommand named by args[1] (default: serve) and returns the exit code.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	subcommand := ""
	if len(args) > 1 {
		subcommand = args[1]
	}
	switch subcommand {
	case "":
		return serve(ctx, getenv, stdout, stderr)
	case "version":
		_, _ = fmt.Fprintln(stdout, version.String())
		return app.ExitOK
	case "healthcheck":
		return app.Healthcheck(ctx, getenv, healthAddrVar, defaultHealthAddr, stderr)
	case "local-deploy-public-key":
		return printLocalDeployPublicKey(getenv, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "usage: %s [version|healthcheck|local-deploy-public-key]\n\nWith no subcommand the service starts and is configured through YUMDRAKE_* environment variables.\nlocal-deploy-public-key prints the public key for YUMDRAKE_LOCAL_RUNNER_SECRET_KEY; set it as YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY on the orchestrator.\n", serviceName)
		return app.ExitUsage
	}
}

// printLocalDeployPublicKey prints the public key that belongs to the runner's
// local secret key (a public value, safe to share). Local secrets mode seals
// deployment credentials to it, so the orchestrator can save them and only
// this runner can read them.
func printLocalDeployPublicKey(getenv func(string) string, stdout, stderr io.Writer) int {
	const variable = "YUMDRAKE_LOCAL_RUNNER_SECRET_KEY"
	key, err := base64.StdEncoding.DecodeString(getenv(variable))
	if err != nil || len(key) != 32 {
		_, _ = fmt.Fprintf(stderr, "%s must be set to standard base64 that decodes to exactly 32 bytes (generate one with: openssl rand -base64 32)\n", variable)
		return app.ExitUsage
	}
	public, err := secrets.DeployPublicKey(key)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: cannot derive the public key\n", variable)
		return app.ExitUsage
	}
	_, _ = fmt.Fprintln(stdout, base64.StdEncoding.EncodeToString(public))
	return app.ExitOK
}

func serve(ctx context.Context, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := config.LoadRunner(getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return app.ExitUsage
	}
	// Built once so that every fake step, in both registrations, shares one world.
	var devFake fake.Options
	if cfg.FakeSteps && cfg.Env == "dev" {
		devFake, err = fakeOptions(cfg)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return app.ExitUsage
		}
	}
	return app.Run(ctx, app.Service{
		Name:   serviceName,
		Common: cfg.Common,
		Addr:   cfg.HealthAddr,
		Fields: []any{"runner_id", cfg.RunnerID, "env", cfg.Env, "fake_steps", cfg.FakeSteps},
		Extend: func(ctx context.Context, log *slog.Logger, pool *pgxpool.Pool, client valkey.Client) (app.Extension, error) {
			bus := wake.New(client, log, wake.WithKeyPrefix(cfg.ValkeyKeyPrefix))
			sink := logs.NewWriter(pool, logFlushEvery, logMaxBatch, time.Now, func(runID int64) {
				bus.Publish(context.Background(), wake.TopicLogs, runID)
			}, log)
			r := newRunner(cfg, devFake, pool, sink, bus, log)
			tracer, tracerLoops, tracerShutdown := app.NewTracer(cfg.Traces, serviceName, cfg.RunnerID, log)
			r.WithTracer(tracer)
			if err := registerExecutors(ctx, cfg, devFake, pool, r, log); err != nil {
				return app.Extension{}, err
			}
			background := []func(context.Context){
				func(ctx context.Context) {
					if err := r.Run(ctx, legWakeups(ctx, bus)); err != nil {
						log.Error("runner stopped with an error", "error", err.Error())
					}
					// Every leg has settled or been released: store what is left of their logs.
					closeCtx, cancel := context.WithTimeout(context.Background(), logCloseTimeout)
					defer cancel()
					if err := sink.Close(closeCtx); err != nil {
						log.Error("could not store the last log lines", "error", err.Error())
					}
					// Every leg that emits has settled: send the spans of the last ones.
					shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), app.TracerShutdownTimeout)
					defer cancelShutdown()
					tracerShutdown(shutdownCtx)
				},
				// AWS throttling this runner saw feeds the orchestrator's AWSThrottles metric.
				func(ctx context.Context) {
					metrics.RunThrottleRecorder(ctx, pool, awsx.TakeThrottles, metrics.ThrottleRecordInterval, log)
				},
			}
			background = append(background, tracerLoops...)
			if cfg.ArtifactDir != "" {
				dir := cfg.ArtifactDir
				background = append(background, func(ctx context.Context) { runArtifactSweeper(ctx, log, dir) })
			}
			return app.Extension{Background: background}, nil
		},
		Prepare: func(ctx context.Context, log *slog.Logger, pool *pgxpool.Pool) error {
			log.Info("waiting for schema", "want_version", db.LatestVersion())
			if err := db.WaitSchema(ctx, pool, cfg.StartupTimeout); err != nil {
				return err
			}
			return app.RequireServiceRole(ctx, log, pool, cfg.Env, "runner")
		},
	}, stdout)
}

// runArtifactSweeper deletes config copies older than artifacts.Retention, once
// at start and then every artifactSweepInterval, until ctx is done.
func runArtifactSweeper(ctx context.Context, log *slog.Logger, dir string) {
	sweep := func() {
		removed, err := artifacts.Sweep(ctx, dir, artifacts.Retention, time.Now())
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("sweeping config copies failed", "error", err.Error())
			}
			return
		}
		if removed > 0 {
			log.Info("swept config copies", "removed", removed)
		}
	}
	sweep()
	ticker := time.NewTicker(artifactSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep()
		}
	}
}

// legWakeups turns "legs" wake-ups into the signal Runner.Run waits on. The
// runner claims by id-less poll, so the run id does not matter.
func legWakeups(ctx context.Context, bus *wake.Bus) <-chan struct{} {
	out := make(chan struct{}, 1)
	ids := bus.Subscribe(ctx, wake.TopicLegs)
	go func() {
		for range ids {
			select {
			case out <- struct{}{}:
			default: // one pending signal is enough
			}
		}
	}()
	return out
}

// newRunner builds the worker pool. Lines go to sink; after each settled leg
// the runner announces its run on the "runs" topic so the orchestrator
// advances it at once. In dev fake mode (YUMDRAKE_ENV=dev and
// YUMDRAKE_FAKE_STEPS=true; config.LoadRunner refuses fakes anywhere else) the
// fakes are registered here with fakeOpts and then replaced by
// registerExecutors, except for the deploy steps, which registerExecutors
// registers again as fakes.
func newRunner(cfg config.Runner, fakeOpts fake.Options, pool *pgxpool.Pool, sink runner.LineSink, bus *wake.Bus, log *slog.Logger) *runner.Runner {
	q := queue.New(pool, cfg.Lease, nil) // nil: the database clock, shared by every runner and orchestrator
	r := runner.New(q, sink, cfg.RunnerID, cfg.Concurrency, cfg.Heartbeat, cfg.Poll, log).
		WithShutdownTimeout(cfg.ShutdownTimeout).
		WithRegistry(pool, 0).
		WithSettledNotifier(func(runID int64) { bus.Publish(context.Background(), wake.TopicRuns, runID) })
	// ECS sets ECS_AGENT_URI in every task; with it the runner keeps service
	// autoscaling from stopping it while a leg is in flight.
	if agent := os.Getenv("ECS_AGENT_URI"); agent != "" {
		r.WithScaleInProtection(runner.ECSProtector{AgentURI: agent, Client: &http.Client{Timeout: 5 * time.Second}})
		log.Info("scale-in protection follows the busy slots")
	}
	if cfg.FakeSteps && cfg.Env == "dev" {
		fake.Register(r, fakeOpts)
		log.Warn("fake steps are registered; nothing real will be changed")
	}
	return r
}

// registerExecutors installs the real step executors on r. The demo
// (YUMDRAKE_FAKE_RESOLVE, which has no AWS or GitHub) keeps every fake. In
// other dev fake modes the real resolve and revalidate replace the fakes, but
// the fake copy-config and ecs-deploy win over the real ones.
func registerExecutors(ctx context.Context, cfg config.Runner, fakeOpts fake.Options, pool *pgxpool.Pool, r *runner.Runner, log *slog.Logger) error {
	if cfg.FakeResolve {
		return nil
	}
	if err := runnerapp.RegisterExecutors(ctx, log, cfg, pool, r); err != nil {
		return err
	}
	if cfg.FakeSteps && cfg.Env == "dev" {
		fake.RegisterDeploySteps(r, fakeOpts)
	}
	return nil
}

// fakeOptions is the dev fake steps' timing and world, from the configuration.
// With YUMDRAKE_FAKE_WORLD_DIR the world is kept in that directory, so runner
// processes that name the same one share the record of pretend changes.
func fakeOptions(cfg config.Runner) (fake.Options, error) {
	opts := fake.Options{StepTime: cfg.FakeStepTime, SlowFor: cfg.FakeSlowFor}
	if cfg.FakeWorldDir == "" {
		opts.World = fake.NewWorld()
		return opts, nil
	}
	world, err := fake.NewFileWorld(cfg.FakeWorldDir)
	if err != nil {
		return fake.Options{}, fmt.Errorf("fake world: %w", err)
	}
	opts.World = world
	return opts, nil
}
