package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/pricing"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rcss-labs/yumdrake/assistant/internal/config"
	"github.com/rcss-labs/yumdrake/assistant/internal/convo"
	"github.com/rcss-labs/yumdrake/assistant/internal/digest"
	"github.com/rcss-labs/yumdrake/assistant/internal/docs"
	"github.com/rcss-labs/yumdrake/assistant/internal/palette"
	"github.com/rcss-labs/yumdrake/assistant/internal/prices"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/fake"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/keys"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/registry"
	"github.com/rcss-labs/yumdrake/assistant/internal/server"
	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
	"github.com/rcss-labs/yumdrake/assistant/internal/turn"
	"github.com/rcss-labs/yumdrake/assistant/internal/version"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
	"github.com/rcss-labs/yumdrake/assistant/internal/yumdrake"
)

const (
	readHeaderTimeout = 10 * time.Second
	retentionEvery    = time.Hour
	userAgentPrefix   = "yumdrake-assistant/"
)

// serve loads the configuration and runs the service until SIGINT or SIGTERM (ctx) and then shuts down.
func serve(ctx context.Context, getenv func(string) string, stderr io.Writer) int {
	cfg, err := config.Load(getenv)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFailure
	}
	logger := newLogger(stderr, cfg.LogLevel)
	if err := runService(ctx, cfg, logger); err != nil {
		logger.Error("assistant stopped", "error", err)
		return exitFailure
	}
	return exitOK
}

func runService(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	if cfg.MigrateOnStart {
		if err := convo.Migrate(ctx, cfg.DatabaseURL); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("open database pool: %w", err)
	}
	defer pool.Close()

	store := convo.NewStore(pool)
	index, err := docs.Embedded()
	if err != nil {
		return err
	}
	awsCfg, err := awsConfig(ctx, cfg)
	if err != nil {
		return err
	}
	keyStore := keys.New(secretsmanager.NewFromConfig(awsCfg), cfg.SecretsPrefix, providerKeys(cfg), time.Now)
	fakeProvider, err := fakeProviderFor(cfg)
	if err != nil {
		return err
	}
	providers := registry.New(registry.Deps{Keys: keyStore, AWS: awsCfg, AllowFake: cfg.AllowFake, Fake: fakeProvider})

	service := &turn.Service{
		Store:     store,
		Providers: providers,
		API:       orchestratorClients(cfg.OrchestratorURL),
		Docs:      index,
		Log:       logger,
	}
	assistantAPI := server.New(server.Deps{
		SharedKey:     cfg.SharedKey.Reveal(),
		Runner:        service,
		Conversations: store,
		Tester:        providers,
		Digester:      &digest.Runner{Providers: providers, Log: logger},
		Palette:       &palette.Runner{Providers: providers, Log: logger},
		Pricer:        priceService(awsCfg),
		Info: wire.Info{
			Version:       version.String(),
			SecretsPrefix: cfg.SecretsPrefix,
			EnvKeys:       keyStore.EnvProviders(),
			AllowFake:     cfg.AllowFake,
		},
		Ready: pool.Ping,
		Log:   logger,
	})

	retentionCtx, stopRetention := context.WithCancel(ctx)
	retentionDone := make(chan struct{})
	go func() {
		defer close(retentionDone)
		convo.RunRetention(retentionCtx, pool, store, cfg.Retention, retentionEvery, time.Now, logger)
	}()
	defer func() {
		stopRetention()
		<-retentionDone
	}()

	httpServer := &http.Server{Addr: cfg.HTTPAddr, Handler: assistantAPI.Handler(), ReadHeaderTimeout: readHeaderTimeout}
	logStart(logger, cfg)
	listenErr := make(chan error, 1)
	go func() { listenErr <- httpServer.ListenAndServe() }()

	select {
	case err := <-listenErr:
		return fmt.Errorf("listen on %s: %w", cfg.HTTPAddr, err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	assistantAPI.Shutdown(shutdownCtx)
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shut down: %w", err)
	}
	logger.Info("assistant stopped")
	return nil
}

// priceService looks prices up in the public AWS price list (its API is served from us-east-1 whatever region the
// models run in) and the public OpenRouter list.
func priceService(awsCfg aws.Config) *prices.Service {
	pricingCfg := awsCfg.Copy()
	pricingCfg.Region = "us-east-1"
	return &prices.Service{
		Bedrock:    prices.Bedrock{API: pricing.NewFromConfig(pricingCfg)},
		OpenRouter: prices.OpenRouter{},
	}
}

func awsConfig(ctx context.Context, cfg config.Config) (aws.Config, error) {
	var opts []func(*awsconfig.LoadOptions) error
	if cfg.AWSRegion != "" {
		opts = append(opts, awsconfig.WithRegion(cfg.AWSRegion))
	}
	if cfg.AWSEndpointURL != "" {
		opts = append(opts, awsconfig.WithBaseEndpoint(cfg.AWSEndpointURL))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return aws.Config{}, fmt.Errorf("load AWS configuration: %w", err)
	}
	return awsCfg, nil
}

func providerKeys(cfg config.Config) map[string]string {
	envKeys := make(map[string]string, len(cfg.EnvKeys))
	for name, key := range cfg.EnvKeys {
		envKeys[name] = key.Reveal()
	}
	return envKeys
}

// fakeProviderFor returns the scripted provider when the operator allows it, and nil otherwise.
func fakeProviderFor(cfg config.Config) (provider.Provider, error) {
	if !cfg.AllowFake {
		return nil, nil
	}
	if cfg.FakeScripts == "" {
		return nil, errors.New("YUMDRAKE_ASSISTANT_FAKE_SCRIPTS is required when YUMDRAKE_ASSISTANT_ALLOW_FAKE is true")
	}
	scripts, err := fake.LoadScripts(cfg.FakeScripts)
	if err != nil {
		return nil, err
	}
	return fake.New(scripts, cfg.FakeRecord), nil
}

// orchestratorClients returns the per-turn API factory: each turn gets a client for its own delegated token.
func orchestratorClients(orchestratorURL string) turn.APIFactory {
	userAgent := userAgentPrefix + version.Version
	return func(token string) (tools.APIClient, error) {
		client, err := yumdrake.New(orchestratorURL, token, userAgent, nil)
		if err != nil {
			return nil, err
		}
		return client, nil
	}
}

// logStart names where the service listens and what it talks to; it never prints a secret.
func logStart(logger *slog.Logger, cfg config.Config) {
	orchestratorHost := ""
	if parsed, err := url.Parse(cfg.OrchestratorURL); err == nil {
		orchestratorHost = parsed.Host
	}
	logger.Info("assistant starting",
		"addr", cfg.HTTPAddr,
		"orchestrator_host", orchestratorHost,
		"retention", cfg.Retention.String(),
		"allow_fake", cfg.AllowFake,
	)
}

// newLogger writes text logs at level; config.Load has already checked the level name.
func newLogger(w io.Writer, level string) *slog.Logger {
	var lvl slog.Level
	_ = lvl.UnmarshalText([]byte(strings.ToUpper(level)))
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: lvl}))
}
