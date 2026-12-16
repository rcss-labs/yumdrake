// Package config loads and validates the environment configuration of the
// Yumdrake orchestrator and runner.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/hostrules"
)

// Common holds the settings shared by both service binaries.
type Common struct {
	// Workspace is where steps that move files between S3 locations and tasks
	// keep their files for the length of a run (YUMDRAKE_WORKSPACE_*). The
	// runner uses it; the orchestrator deletes a run's prefix when the run ends.
	Workspace Workspace
	// Traces is the span export (YUMDRAKE_TRACES and the OTEL_* variables).
	Traces Traces

	DatabaseURL string
	ValkeyAddr  string
	// ValkeyPassword is the Valkey AUTH password (YUMDRAKE_VALKEY_PASSWORD).
	// Optional; empty means no AUTH is sent.
	ValkeyPassword Secret
	// ValkeyUsername is the Valkey ACL user (YUMDRAKE_VALKEY_USERNAME).
	// Optional; it needs ValkeyPassword.
	ValkeyUsername string
	// ValkeyTLS connects to Valkey over TLS (YUMDRAKE_VALKEY_TLS, "true" or
	// "false", default false). ElastiCache with encryption in transit needs it.
	ValkeyTLS bool
	// Env is "dev" or "prod" (YUMDRAKE_ENV, default prod). Fake steps and the
	// public demo key are allowed only in dev.
	Env             string
	LogLevel        slog.Level
	ShutdownTimeout time.Duration
	StartupTimeout  time.Duration
	// AWS holds the deployment-wide AWS settings (YUMDRAKE_AWS_ENDPOINT_URL).
	AWS awsx.Options

	SecretSettings
}

// Orchestrator holds the settings of the orchestrator service.
type Orchestrator struct {
	Common
	HTTPAddr       string
	MigrateOnStart bool
	// MigrateTimeout bounds the schema migration, separately from StartupTimeout.
	MigrateTimeout time.Duration
	// MigrateDatabaseURL (YUMDRAKE_MIGRATE_DATABASE_URL) is a connection used
	// only for migrations; empty means migrations use DatabaseURL.
	// MigrateDatabasePassword (YUMDRAKE_MIGRATE_DATABASE_PASSWORD) is its
	// password.
	MigrateDatabaseURL      string
	MigrateDatabasePassword Secret
	// TrustedProxies (YUMDRAKE_TRUSTED_PROXIES, comma-separated IPs or CIDRs)
	// are the proxies whose X-Forwarded-For header is believed.
	TrustedProxies []netip.Prefix
	// MaxEventStreams (YUMDRAKE_MAX_EVENT_STREAMS, 1..10000, default 200) and
	// MaxEventStreamsPerUser (YUMDRAKE_MAX_EVENT_STREAMS_PER_USER, 1..100,
	// default 8) bound the open event streams.
	MaxEventStreams        int
	MaxEventStreamsPerUser int
	// JobSecretsAccount (YUMDRAKE_SECRETS_ACCOUNT, 12 digits) is the AWS account
	// the orchestrator runs in: a secret reference must point into it. Unset
	// means secret references cannot be created yet. JobSecretsPrefix
	// (YUMDRAKE_SECRETS_PREFIX, default yumdrake-jobs/) is where the secrets'
	// names must start.
	JobSecretsAccount string
	JobSecretsPrefix  string
	// WebhookAllow (YUMDRAKE_WEBHOOK_ALLOW, comma-separated CIDRs, addresses,
	// host names and *.suffix patterns) lets the webhooks of jobs reach private
	// networks: they are refused for them by default (10/8, 172.16/12,
	// 192.168/16, 100.64/10, fc00::/7). It never lets in loopback, link-local or
	// metadata addresses.
	WebhookAllow hostrules.Rules
	// PublicURL is the address users reach the service at (scheme, host and
	// optional port, no trailing slash). Cookie requests must come from it.
	PublicURL string
	// ValkeyKeyPrefix goes in front of the Valkey keys of sessions and sign-in
	// counters. Empty by default; set it to tell apart services (or test runs)
	// that share one Valkey.
	ValkeyKeyPrefix string
	// LogArchiveDir is the directory settled legs' logs are archived to. Empty
	// means no directory archive (see LogBucket).
	LogArchiveDir string
	// LogBucket (YUMDRAKE_LOG_BUCKET) is the S3 bucket settled legs' logs are
	// archived to instead of LogArchiveDir; setting both is a config error.
	LogBucket string
	// LogArchiveInterval is how often settled legs are archived, and
	// LogArchiveAfter how long a leg must have been settled first. Both apply
	// only when LogArchiveDir is set.
	LogArchiveInterval, LogArchiveAfter time.Duration
	LogArchiveRetention                 time.Duration
	// SweepInterval is how often the engine loop sweeps expired leases and
	// advances every active run, whether or not a wake-up arrived.
	SweepInterval time.Duration
	// RunnerGoneAfter is how long a runner may stay silent before the queue
	// and System health pages stop counting it (YUMDRAKE_RUNNER_GONE_AFTER,
	// default 2m).
	RunnerGoneAfter time.Duration
	// SlackAPIURL is the Slack Web API base (YUMDRAKE_SLACK_API_URL, default
	// https://slack.com/api); tests point it at a fake. NotifyInterval is how
	// often the sender looks for due notifications (YUMDRAKE_NOTIFY_INTERVAL, 5s).
	SlackAPIURL    string
	NotifyInterval time.Duration
	// LimitPerEnvironment and LimitPerAccount cap the legs running at once.
	LimitPerEnvironment, LimitPerAccount int
	// OpenRunsPerUser (YUMDRAKE_OPEN_RUNS_PER_USER, default 20) and
	// OpenRunsPerEnvironment (YUMDRAKE_OPEN_RUNS_PER_ENVIRONMENT, default 100)
	// cap the runs that are resolving, planned, waiting for approval or queued.
	OpenRunsPerUser, OpenRunsPerEnvironment int
	// TokenSSOMaxAge is how old the last SSO sign-in of a SAML user may be for
	// their CLI tokens to keep working (YUMDRAKE_TOKEN_SSO_MAX_AGE, default 168h,
	// at least 1h).
	TokenSSOMaxAge time.Duration
	// Metrics says which metric outputs are on (YUMDRAKE_METRICS, a
	// comma-separated list; empty is off, the default): EMF writes CloudWatch
	// embedded metric format lines to standard output every MetricsInterval, Prometheus
	// serves /metrics on MetricsAddr. MetricsDimensions are put on every EMF
	// metric (YUMDRAKE_METRICS_DIMENSIONS, "Name=value,Name=value").
	Metrics           MetricsExport
	MetricsDimensions map[string]string
	// MetricsAddr (YUMDRAKE_METRICS_ADDR) is where /metrics is served, and
	// MetricsToken (YUMDRAKE_METRICS_TOKEN) the optional bearer token it needs.
	MetricsAddr  string
	MetricsToken Secret
	// MetricsInterval (YUMDRAKE_METRICS_INTERVAL, default 60s) is how often the
	// EMF metrics are written and the length of the window their counters
	// cover: 10s, 30s or a multiple of 60s. Under 60s the metrics are
	// CloudWatch high-resolution metrics.
	MetricsInterval time.Duration
	// AssistantURL (YUMDRAKE_ASSISTANT_URL) is the assistant's internal address,
	// an absolute http or https URL with a host and no path, query or user info.
	// AssistantSharedKey (YUMDRAKE_ASSISTANT_SHARED_KEY, at least 32 characters)
	// signs the calls to it. Both are empty when the assistant is not configured
	// and must be set together. AssistantDatabasePassword
	// (YUMDRAKE_ASSISTANT_DATABASE_PASSWORD, optional) is the password of the
	// assistant's database role, read by migrate. AssistantAllowFake
	// (YUMDRAKE_ASSISTANT_ALLOW_FAKE, "true" or "false", default false) lets the
	// fake provider be used.
	AssistantURL              string
	AssistantSharedKey        Secret
	AssistantDatabasePassword Secret
	AssistantAllowFake        bool
	// AuditStream is where audit events are sent and how often they are sealed.
	AuditStream AuditStream

	SyncSettings
}

// Workspace holds the settings of the run workspace.
type Workspace struct {
	// Bucket (YUMDRAKE_WORKSPACE_BUCKET) is in Yumdrake's own account and is used
	// with the service's own identity. Empty: jobs that use a workspace action
	// fail their plan.
	Bucket string
	// Prefix (YUMDRAKE_WORKSPACE_PREFIX) goes in front of "runs/<run id>/"; it is
	// empty or ends with a slash.
	Prefix string
	// MaxUnpackedBytes (YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES, default 2 GiB) and
	// MaxEntries (YUMDRAKE_WORKSPACE_MAX_ENTRIES, default 100000) bound what
	// unpacking one folder entry may produce.
	MaxUnpackedBytes int64
	MaxEntries       int
}

// Configured says whether a workspace bucket is set.
func (w Workspace) Configured() bool { return w.Bucket != "" }

// Runner holds the settings of the runner service.
type Runner struct {
	Common
	HealthAddr string
	RunnerID   string

	// ArtifactBucket (YUMDRAKE_ARTIFACT_BUCKET) holds config copies in S3, or
	// ArtifactDir (YUMDRAKE_ARTIFACT_DIR) holds them as encrypted files;
	// exactly one of the two is required. ArtifactKMSKeyID (YUMDRAKE_ARTIFACT_KMS_KEY_ID, optional) selects KMS
	// encryption instead of S3-managed keys.
	ArtifactBucket   string
	ArtifactKMSKeyID string
	// GitHubAPIURL (YUMDRAKE_GITHUB_API_URL, default https://api.github.com)
	// is where resolving reads env files from.
	GitHubAPIURL string
	// ValkeyKeyPrefix goes in front of the Valkey channels; it must equal the
	// orchestrator's so that wake-ups reach each other.
	ValkeyKeyPrefix string
	// FakeSteps registers the fake step executors instead of real ones.
	FakeSteps bool
	// FakeResolve keeps the fake resolve and revalidate steps instead of
	// replacing them with the real ones (YUMDRAKE_FAKE_RESOLVE; the demo has no
	// AWS or GitHub). Only with FakeSteps.
	FakeResolve bool
	// FakeWorldDir (YUMDRAKE_FAKE_WORLD_DIR) is a directory where the fake
	// steps record every pretend change, shared by all runner processes that
	// name it, so a change made by one runner is visible to the runner that
	// takes its leg over. Empty keeps the record in the process. Only with
	// FakeSteps; must be an absolute path.
	FakeWorldDir string
	// FakeStepTime (YUMDRAKE_FAKE_STEP_TIME, default 2s) is how long a normal
	// fake step takes, and FakeSlowFor (YUMDRAKE_FAKE_SLOW_FOR, default 30s)
	// how long a "slow" or "wait" one does. Only with FakeSteps.
	FakeStepTime, FakeSlowFor time.Duration
	// ArtifactDir is the directory for config copies (YUMDRAKE_ARTIFACT_DIR),
	// an alternative to ArtifactBucket.
	ArtifactDir string
	// Concurrency is how many legs one runner executes at once.
	Concurrency int
	// Lease is how long a claimed leg stays with its runner without a
	// heartbeat. Heartbeat is how often the runner renews it (shorter than
	// Lease) and Poll how often it looks for queued legs on its own.
	Lease, Heartbeat, Poll time.Duration
	// RolloutPoll (YUMDRAKE_ROLLOUT_POLL, default 5s) is how often ecs-deploy
	// checks a service's rollout. RolloutTimeout (YUMDRAKE_ROLLOUT_TIMEOUT,
	// default 15m) is how long it waits before it reports the rollout unconfirmed.
	RolloutPoll, RolloutTimeout time.Duration
	// PromoteMaxBytes (YUMDRAKE_PROMOTE_MAX_BYTES, default 10 GiB) is the largest
	// image an ecr-promote step plans to copy.
	PromoteMaxBytes int64

	// RunCode is where run-code steps start their one-off tasks
	// (YUMDRAKE_RUN_CODE_*), with the runner's own identity.
	RunCode RunCode

	// JobSecretsAccount (YUMDRAKE_SECRETS_ACCOUNT) and JobSecretsPrefix
	// (YUMDRAKE_SECRETS_PREFIX, default yumdrake-jobs/) are what the orchestrator
	// has: the plan checks that every secret ARN it pins is in that account and
	// under that prefix. With no account, a step that uses secrets fails its plan.
	JobSecretsAccount string
	JobSecretsPrefix  string

	// VerifyURLDeny (YUMDRAKE_VERIFY_URL_DENY) and VerifyURLAllow
	// (YUMDRAKE_VERIFY_URL_ALLOW) are the operator's limits on the URLs a verify
	// step may call: comma-separated CIDRs, addresses, host names and *.suffix
	// patterns. A host that matches a deny entry, or whose connected address is
	// in a deny CIDR, is refused; when the allow list is set only matching hosts
	// and addresses are called. Deny wins over allow.
	VerifyURLDeny, VerifyURLAllow hostrules.Rules

	// HTTPRequestAllow (YUMDRAKE_HTTP_REQUEST_ALLOW, comma-separated CIDRs,
	// addresses, host names and *.suffix patterns) names the private addresses
	// an http-request step may call; with it unset, private addresses are refused.
	// Loopback, link-local and metadata addresses are never allowed.
	HTTPRequestAllow hostrules.Rules

	// TempDir (YUMDRAKE_TEMP_DIR, an absolute path; default the operating
	// system's temp directory) is where s3-publish unpacks the folder it
	// publishes; it needs room for the workspace unpack limit plus the archive.
	TempDir string
}

// RunCode holds the settings of the run-code step. The runner starts the task
// in Yumdrake's own account and region with its own AWS identity, so none of
// these is a deployment role.
type RunCode struct {
	// Cluster (YUMDRAKE_RUN_CODE_CLUSTER) is the ECS cluster's name or ARN.
	Cluster string
	// Subnets and SecurityGroups (YUMDRAKE_RUN_CODE_SUBNETS and
	// YUMDRAKE_RUN_CODE_SECURITY_GROUPS, comma separated) are the task's network.
	Subnets, SecurityGroups []string
	// AssignPublicIP (YUMDRAKE_RUN_CODE_ASSIGN_PUBLIC_IP, default false) gives the
	// task a public address; needed when the subnets have no NAT or endpoints.
	AssignPublicIP bool
	// ExecutionRoleARN (YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN) pulls the image and
	// writes the log. TaskRoleARN (YUMDRAKE_RUN_CODE_TASK_ROLE_ARN, optional) is
	// what the user's code runs as; it needs no permission for Yumdrake to work.
	ExecutionRoleARN, TaskRoleARN string
	// LogGroup (YUMDRAKE_RUN_CODE_LOG_GROUP) must exist; the tasks log to it.
	LogGroup string
	// CapacityProvider (YUMDRAKE_RUN_CODE_CAPACITY_PROVIDER, default FARGATE_SPOT).
	CapacityProvider string
	// CPUArchitecture (YUMDRAKE_RUN_CODE_CPU_ARCHITECTURE, X86_64 or ARM64,
	// default X86_64) must match the images the jobs name.
	CPUArchitecture string
	// PresignEndpoint (YUMDRAKE_RUN_CODE_S3_ENDPOINT, optional) is the S3 address
	// put in the links the task uses, for an emulator whose address differs
	// between the runner and a container. Empty means the runner's own.
	PresignEndpoint string
}

// Missing lists the variables a run-code step needs that are not set.
func (r RunCode) Missing() []string {
	var missing []string
	for _, setting := range []struct {
		name string
		set  bool
	}{
		{"YUMDRAKE_RUN_CODE_CLUSTER", r.Cluster != ""},
		{"YUMDRAKE_RUN_CODE_SUBNETS", len(r.Subnets) > 0},
		{"YUMDRAKE_RUN_CODE_SECURITY_GROUPS", len(r.SecurityGroups) > 0},
		{"YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN", r.ExecutionRoleARN != ""},
		{"YUMDRAKE_RUN_CODE_LOG_GROUP", r.LogGroup != ""},
	} {
		if !setting.set {
			missing = append(missing, setting.name)
		}
	}
	return missing
}

// Configured says whether every required run-code setting is set.
func (r RunCode) Configured() bool { return len(r.Missing()) == 0 }

const redactedPassword = "REDACTED"

const minTokenSSOMaxAge = time.Hour

// minRunnerGoneAfter is twice runner.RegistryInterval (10s, which this package
// does not import): a runner reports once per interval, so one lost or slow
// report must not flip a healthy runner to gone.
const minRunnerGoneAfter = 20 * time.Second

var (
	bucketNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	kmsKeyIDPattern   = regexp.MustCompile(`^[A-Za-z0-9:/_+=,.@-]{1,1000}$`)
)

var keyPrefixPattern = regexp.MustCompile(`^[A-Za-z0-9_:-]{0,64}$`)

// loader collects problems so that every one is reported at once.
type loader struct {
	getenv   func(string) string
	problems []error
	// noValkey is set for the one-off commands that never connect to Valkey:
	// its address and password are checked when given, but not required.
	noValkey bool
}

func (l *loader) fail(variable, reason string) {
	l.problems = append(l.problems, fmt.Errorf("config: %s: %s", variable, reason))
}

func (l *loader) err() error {
	return errors.Join(l.problems...)
}

// refusePlaceholder fails when a password still has the <placeholder> form of
// deploy/compose/.env.example, so a forgotten edit cannot run with a public
// password. The value is never echoed.
func (l *loader) refusePlaceholder(variable, value string) {
	if len(value) >= 2 && strings.HasPrefix(value, "<") && strings.HasSuffix(value, ">") {
		l.fail(variable, "is still the <placeholder> from .env.example; set a generated password")
	}
}

func (l *loader) loadCommon(service string) Common {
	var c Common
	c.Workspace = l.workspace()

	c.DatabaseURL = l.getenv("YUMDRAKE_DATABASE_URL")
	if reason := validateDatabaseURL(c.DatabaseURL); reason != "" {
		l.fail("YUMDRAKE_DATABASE_URL", reason)
	}

	c.ValkeyAddr = l.getenv("YUMDRAKE_VALKEY_ADDR")
	if c.ValkeyAddr == "" {
		if !l.noValkey {
			l.fail("YUMDRAKE_VALKEY_ADDR", "is required")
		}
	} else if reason := validateHostPort(c.ValkeyAddr); reason != "" {
		l.fail("YUMDRAKE_VALKEY_ADDR", reason)
	}

	c.ValkeyPassword = Secret(l.getenv("YUMDRAKE_VALKEY_PASSWORD"))
	l.refusePlaceholder("YUMDRAKE_VALKEY_PASSWORD", c.ValkeyPassword.Reveal())
	l.refusePlaceholder("PGPASSWORD", l.getenv("PGPASSWORD"))
	c.ValkeyUsername = l.getenv("YUMDRAKE_VALKEY_USERNAME")
	if c.ValkeyUsername != "" && c.ValkeyPassword.Reveal() == "" {
		l.fail("YUMDRAKE_VALKEY_USERNAME", "needs YUMDRAKE_VALKEY_PASSWORD to be set")
	}
	switch raw := l.valueOr("YUMDRAKE_VALKEY_TLS", "false"); raw {
	case "true":
		c.ValkeyTLS = true
	case "false":
		c.ValkeyTLS = false
	default:
		l.fail("YUMDRAKE_VALKEY_TLS", `must be "true" or "false"`)
	}

	switch c.Env = l.valueOr("YUMDRAKE_ENV", "prod"); c.Env {
	case "dev", "prod":
	default:
		l.fail("YUMDRAKE_ENV", `must be "dev" or "prod"`)
	}

	if c.Env != "dev" && c.ValkeyPassword.Reveal() == "" && !l.noValkey {
		l.fail("YUMDRAKE_VALKEY_PASSWORD", "is required outside dev: Valkey holds sessions and sign-in state, so it must not accept unauthenticated clients")
	}

	c.LogLevel = l.logLevel("YUMDRAKE_LOG_LEVEL", "info")
	c.ShutdownTimeout = l.duration("YUMDRAKE_SHUTDOWN_TIMEOUT", "20s")
	c.StartupTimeout = l.duration("YUMDRAKE_STARTUP_TIMEOUT", "60s")
	c.SecretSettings = l.loadSecretSettings(service)
	if c.Env != "dev" {
		l.refusePublicLocalKeys(c.SecretSettings)
	}

	c.AWS.EndpointURL = l.getenv("YUMDRAKE_AWS_ENDPOINT_URL")
	if c.AWS.EndpointURL != "" {
		if reason := validateHTTPURL(c.AWS.EndpointURL); reason != "" {
			l.fail("YUMDRAKE_AWS_ENDPOINT_URL", reason)
		}
	}
	c.Traces = l.traces(service)
	return c
}

// LoadOrchestrator reads the orchestrator configuration from getenv.
func LoadOrchestrator(getenv func(string) string) (Orchestrator, error) {
	return loadOrchestrator(&loader{getenv: getenv})
}

// LoadOrchestratorWithoutValkey is LoadOrchestrator for the one-off commands
// that only use the database (migrate, create-admin, reset-password): the
// Valkey address and password are not required, so those tasks need not be
// given a credential they never use.
func LoadOrchestratorWithoutValkey(getenv func(string) string) (Orchestrator, error) {
	return loadOrchestrator(&loader{getenv: getenv, noValkey: true})
}

func loadOrchestrator(l *loader) (Orchestrator, error) {
	var cfg Orchestrator
	cfg.Common = l.loadCommon(serviceOrchestrator)
	cfg.HTTPAddr = l.hostPort("YUMDRAKE_HTTP_ADDR", ":8080")

	cfg.MigrateTimeout = l.duration("YUMDRAKE_MIGRATE_TIMEOUT", "10m")

	switch raw := l.valueOr("YUMDRAKE_MIGRATE_ON_START", "true"); raw {
	case "true":
		cfg.MigrateOnStart = true
	case "false":
		cfg.MigrateOnStart = false
	default:
		l.fail("YUMDRAKE_MIGRATE_ON_START", `must be "true" or "false"`)
	}

	cfg.MigrateDatabaseURL = l.getenv("YUMDRAKE_MIGRATE_DATABASE_URL")
	if cfg.MigrateDatabaseURL != "" {
		if reason := validateDatabaseURL(cfg.MigrateDatabaseURL); reason != "" {
			l.fail("YUMDRAKE_MIGRATE_DATABASE_URL", reason)
		}
	}
	cfg.MigrateDatabasePassword = Secret(l.getenv("YUMDRAKE_MIGRATE_DATABASE_PASSWORD"))
	l.refusePlaceholder("YUMDRAKE_MIGRATE_DATABASE_PASSWORD", cfg.MigrateDatabasePassword.Reveal())
	cfg.TrustedProxies = l.trustedProxies("YUMDRAKE_TRUSTED_PROXIES")
	cfg.MaxEventStreams = l.intInRange("YUMDRAKE_MAX_EVENT_STREAMS", "200", 1, 10000)
	cfg.MaxEventStreamsPerUser = l.intInRange("YUMDRAKE_MAX_EVENT_STREAMS_PER_USER", "8", 1, 100)
	cfg.JobSecretsAccount, cfg.JobSecretsPrefix = l.jobSecrets()
	cfg.WebhookAllow = l.hostRules("YUMDRAKE_WEBHOOK_ALLOW")

	cfg.PublicURL = l.publicURL("YUMDRAKE_PUBLIC_URL")
	if cfg.Env == "dev" && cfg.PublicURL != "" {
		// publicURL already validated and normalised the value.
		if u, err := url.Parse(cfg.PublicURL); err == nil && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" {
			l.fail("YUMDRAKE_ENV", "dev is allowed only when YUMDRAKE_PUBLIC_URL is on localhost or 127.0.0.1")
		}
	}
	cfg.ValkeyKeyPrefix = l.keyPrefix()
	cfg.LogArchiveDir = l.getenv("YUMDRAKE_LOG_ARCHIVE_DIR")
	if cfg.LogArchiveDir != "" && !filepath.IsAbs(cfg.LogArchiveDir) {
		l.fail("YUMDRAKE_LOG_ARCHIVE_DIR", "must be an absolute path")
	}
	cfg.LogBucket = l.getenv("YUMDRAKE_LOG_BUCKET")
	if cfg.LogBucket != "" {
		if !bucketNamePattern.MatchString(cfg.LogBucket) || strings.Contains(cfg.LogBucket, "..") {
			l.fail("YUMDRAKE_LOG_BUCKET", "must be a valid S3 bucket name (3 to 63 lowercase letters, digits, '-' or '.')")
		}
		if cfg.LogArchiveDir != "" {
			l.fail("YUMDRAKE_LOG_BUCKET", "cannot be combined with YUMDRAKE_LOG_ARCHIVE_DIR; set only one of them")
		}
	}
	cfg.LogArchiveInterval = l.duration("YUMDRAKE_LOG_ARCHIVE_INTERVAL", "1m")
	cfg.LogArchiveAfter = l.duration("YUMDRAKE_LOG_ARCHIVE_AFTER", "1h")
	cfg.LogArchiveRetention = l.durationOrZero("YUMDRAKE_LOG_ARCHIVE_RETENTION", "8760h")
	cfg.SweepInterval = l.duration("YUMDRAKE_SWEEP_INTERVAL", "2s")
	cfg.RunnerGoneAfter = l.duration("YUMDRAKE_RUNNER_GONE_AFTER", "2m")
	if cfg.RunnerGoneAfter > 0 && cfg.RunnerGoneAfter < minRunnerGoneAfter {
		l.fail("YUMDRAKE_RUNNER_GONE_AFTER", "must be at least 20s, twice the 10s interval at which a runner reports")
	}
	cfg.SlackAPIURL = l.valueOr("YUMDRAKE_SLACK_API_URL", "https://slack.com/api")
	if reason := validateHTTPURL(cfg.SlackAPIURL); reason != "" {
		l.fail("YUMDRAKE_SLACK_API_URL", reason)
	}
	cfg.NotifyInterval = l.duration("YUMDRAKE_NOTIFY_INTERVAL", "5s")
	cfg.LimitPerEnvironment = l.positiveInt("YUMDRAKE_LIMIT_PER_ENVIRONMENT", "10")
	cfg.LimitPerAccount = l.positiveInt("YUMDRAKE_LIMIT_PER_ACCOUNT", "20")
	cfg.OpenRunsPerUser = l.positiveInt("YUMDRAKE_OPEN_RUNS_PER_USER", "20")
	cfg.OpenRunsPerEnvironment = l.positiveInt("YUMDRAKE_OPEN_RUNS_PER_ENVIRONMENT", "100")
	cfg.TokenSSOMaxAge = l.duration("YUMDRAKE_TOKEN_SSO_MAX_AGE", "168h")
	if cfg.TokenSSOMaxAge > 0 && cfg.TokenSSOMaxAge < minTokenSSOMaxAge {
		l.fail("YUMDRAKE_TOKEN_SSO_MAX_AGE", "must be at least 1h")
	}
	cfg.Metrics = l.metricsExport("YUMDRAKE_METRICS")
	cfg.MetricsInterval = l.metricsInterval("YUMDRAKE_METRICS_INTERVAL")
	l.metricsListener(&cfg)
	cfg.AuditStream = l.auditStream()
	cfg.MetricsDimensions = l.metricDimensions("YUMDRAKE_METRICS_DIMENSIONS")
	l.loadAssistant(&cfg)
	cfg.SyncSettings = l.loadSyncSettings()

	if err := l.err(); err != nil {
		return Orchestrator{}, err
	}
	return cfg, nil
}

// loadAssistant reads the assistant's settings. The URL and the shared key are
// set together or not at all; messages name the missing one and never echo a
// value.
func (l *loader) loadAssistant(cfg *Orchestrator) {
	const urlVariable, keyVariable = "YUMDRAKE_ASSISTANT_URL", "YUMDRAKE_ASSISTANT_SHARED_KEY"
	rawURL, rawKey := l.getenv(urlVariable), l.getenv(keyVariable)
	switch {
	case rawURL == "" && rawKey != "":
		l.fail(urlVariable, "is required when "+keyVariable+" is set")
	case rawURL != "" && rawKey == "":
		l.fail(keyVariable, "is required when "+urlVariable+" is set")
	}
	if rawURL != "" {
		cfg.AssistantURL = rawURL
		if reason := validateAssistantURL(rawURL); reason != "" {
			l.fail(urlVariable, reason)
		}
	}
	if rawKey != "" {
		cfg.AssistantSharedKey = Secret(rawKey)
		if len(rawKey) < 32 {
			l.fail(keyVariable, "must be at least 32 characters")
		}
		l.refusePlaceholder(keyVariable, rawKey)
	}
	cfg.AssistantDatabasePassword = Secret(l.getenv("YUMDRAKE_ASSISTANT_DATABASE_PASSWORD"))
	l.refusePlaceholder("YUMDRAKE_ASSISTANT_DATABASE_PASSWORD", cfg.AssistantDatabasePassword.Reveal())
	switch raw := l.valueOr("YUMDRAKE_ASSISTANT_ALLOW_FAKE", "false"); raw {
	case "true":
		cfg.AssistantAllowFake = true
	case "false":
	default:
		l.fail("YUMDRAKE_ASSISTANT_ALLOW_FAKE", `must be "true" or "false"`)
	}
}

// validateAssistantURL returns the reason raw is not an absolute http or https
// URL with a host and no path, query or user info, or "" when it is.
func validateAssistantURL(raw string) string {
	if reason := validateHTTPURL(raw); reason != "" {
		return reason
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "is not a valid URL"
	}
	if u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.User != nil {
		return "must be a bare address such as http://assistant:8090, with no path, query or user info"
	}
	return ""
}

// LoadRunner reads the runner configuration from getenv.
func LoadRunner(getenv func(string) string) (Runner, error) {
	l := &loader{getenv: getenv}
	var cfg Runner
	cfg.Common = l.loadCommon(serviceRunner)
	cfg.HealthAddr = l.hostPort("YUMDRAKE_HEALTH_ADDR", "127.0.0.1:8081")
	cfg.ValkeyKeyPrefix = l.keyPrefix()

	cfg.RunnerID = getenv("YUMDRAKE_RUNNER_ID")
	if cfg.RunnerID == "" {
		hostname, err := os.Hostname()
		if err != nil || hostname == "" {
			l.fail("YUMDRAKE_RUNNER_ID", "is not set and the host name could not be determined")
		}
		cfg.RunnerID = hostname
	}

	cfg.ArtifactBucket = l.getenv("YUMDRAKE_ARTIFACT_BUCKET")
	if cfg.ArtifactBucket != "" && (!bucketNamePattern.MatchString(cfg.ArtifactBucket) || strings.Contains(cfg.ArtifactBucket, "..")) {
		l.fail("YUMDRAKE_ARTIFACT_BUCKET", "must be a valid S3 bucket name (3 to 63 lowercase letters, digits, '-' or '.')")
	}
	cfg.ArtifactKMSKeyID = l.getenv("YUMDRAKE_ARTIFACT_KMS_KEY_ID")
	if cfg.ArtifactKMSKeyID != "" && !kmsKeyIDPattern.MatchString(cfg.ArtifactKMSKeyID) {
		l.fail("YUMDRAKE_ARTIFACT_KMS_KEY_ID", "must be a KMS key id, key ARN or alias without spaces")
	}
	cfg.GitHubAPIURL = l.githubAPIURL()
	switch raw := l.valueOr("YUMDRAKE_FAKE_STEPS", "false"); raw {
	case "true":
		cfg.FakeSteps = true
	case "false":
	default:
		l.fail("YUMDRAKE_FAKE_STEPS", `must be "true" or "false"`)
	}
	if cfg.FakeSteps && cfg.Env != "dev" {
		l.fail("YUMDRAKE_FAKE_STEPS", `is allowed only with YUMDRAKE_ENV=dev`)
	}
	switch raw := l.valueOr("YUMDRAKE_FAKE_RESOLVE", "false"); raw {
	case "true":
		cfg.FakeResolve = true
	case "false":
	default:
		l.fail("YUMDRAKE_FAKE_RESOLVE", `must be "true" or "false"`)
	}
	if cfg.FakeResolve && !cfg.FakeSteps {
		l.fail("YUMDRAKE_FAKE_RESOLVE", `needs YUMDRAKE_FAKE_STEPS=true (and so YUMDRAKE_ENV=dev)`)
	}
	cfg.FakeWorldDir = l.getenv("YUMDRAKE_FAKE_WORLD_DIR")
	if cfg.FakeWorldDir != "" && !filepath.IsAbs(cfg.FakeWorldDir) {
		l.fail("YUMDRAKE_FAKE_WORLD_DIR", "must be an absolute path")
	}
	cfg.FakeStepTime = l.duration("YUMDRAKE_FAKE_STEP_TIME", "2s")
	cfg.FakeSlowFor = l.duration("YUMDRAKE_FAKE_SLOW_FOR", "30s")
	if !cfg.FakeSteps {
		for _, variable := range []string{"YUMDRAKE_FAKE_WORLD_DIR", "YUMDRAKE_FAKE_STEP_TIME", "YUMDRAKE_FAKE_SLOW_FOR"} {
			if l.getenv(variable) != "" {
				l.fail(variable, "is allowed only with YUMDRAKE_FAKE_STEPS=true")
			}
		}
	}
	cfg.ArtifactDir = l.getenv("YUMDRAKE_ARTIFACT_DIR")
	if cfg.ArtifactDir != "" && !filepath.IsAbs(cfg.ArtifactDir) {
		l.fail("YUMDRAKE_ARTIFACT_DIR", "must be an absolute path")
	}
	switch {
	case cfg.ArtifactBucket == "" && cfg.ArtifactDir == "":
		l.fail("YUMDRAKE_ARTIFACT_BUCKET", "or YUMDRAKE_ARTIFACT_DIR is required (exactly one of them)")
	case cfg.ArtifactBucket != "" && cfg.ArtifactDir != "":
		l.fail("YUMDRAKE_ARTIFACT_BUCKET", "and YUMDRAKE_ARTIFACT_DIR cannot both be set (exactly one of them)")
	}
	cfg.Concurrency = l.positiveInt("YUMDRAKE_RUNNER_CONCURRENCY", "8")
	cfg.Lease = l.duration("YUMDRAKE_LEASE", "30s")
	cfg.Heartbeat = l.duration("YUMDRAKE_HEARTBEAT", "10s")
	cfg.Poll = l.duration("YUMDRAKE_RUNNER_POLL", "2s")
	cfg.RolloutPoll = l.duration("YUMDRAKE_ROLLOUT_POLL", "5s")
	cfg.RolloutTimeout = l.duration("YUMDRAKE_ROLLOUT_TIMEOUT", "15m")
	cfg.PromoteMaxBytes = l.positiveInt64("YUMDRAKE_PROMOTE_MAX_BYTES", "10737418240")
	cfg.RunCode = l.runCode()
	cfg.JobSecretsAccount, cfg.JobSecretsPrefix = l.jobSecrets()
	cfg.VerifyURLDeny = l.hostRules("YUMDRAKE_VERIFY_URL_DENY")
	cfg.VerifyURLAllow = l.hostRules("YUMDRAKE_VERIFY_URL_ALLOW")
	cfg.HTTPRequestAllow = l.hostRules("YUMDRAKE_HTTP_REQUEST_ALLOW")
	cfg.TempDir = l.getenv("YUMDRAKE_TEMP_DIR")
	if cfg.TempDir != "" && !filepath.IsAbs(cfg.TempDir) {
		l.fail("YUMDRAKE_TEMP_DIR", "must be an absolute path")
	}
	if cfg.Lease > 0 && cfg.Heartbeat >= cfg.Lease {
		l.fail("YUMDRAKE_HEARTBEAT", "must be shorter than YUMDRAKE_LEASE")
	}

	if err := l.err(); err != nil {
		return Runner{}, err
	}
	return cfg, nil
}

// hostRules reads a comma-separated list of CIDRs, addresses, host names and
// *.suffix patterns. A bad entry is not echoed back (it could be anything).
func (l *loader) hostRules(variable string) hostrules.Rules {
	rules, err := hostrules.Parse(hostrules.Split(l.getenv(variable)))
	if err != nil {
		l.fail(variable, "must list CIDRs, IP addresses, host names or *.suffix patterns, separated by commas")
		return hostrules.Rules{}
	}
	return rules
}

// publicURL reads the address users reach the service at. It must be https,
// except for http on localhost or 127.0.0.1 (development), and consist of
// scheme, host and optional port only. A trailing slash is dropped. Messages
// never echo the value because it could carry user info.
func (l *loader) publicURL(variable string) string {
	raw := l.getenv(variable)
	if raw == "" {
		l.fail(variable, "is required")
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		l.fail(variable, "must be a URL such as https://yumdrake.example.com")
		return ""
	}
	loopback := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
	switch {
	case u.Scheme != "https" && (u.Scheme != "http" || !loopback):
		l.fail(variable, "must use https:// (http:// is allowed only for localhost and 127.0.0.1)")
		return ""
	case u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "":
		l.fail(variable, "must be only a scheme, host and optional port")
		return ""
	}
	return u.Scheme + "://" + u.Host
}

const maxMetricDimensions = 30

// MetricNames are the metric names the orchestrator emits (internal/metrics
// cannot be imported here: it would make an import cycle). A dimension may not
// use one; a test in internal/metrics keeps this list in step with Collect.
var MetricNames = []string{
	"QueueDepth", "OldestQueuedLegAge", "ActiveRunners", "RunnerUtilization", "ExpiredLeases", "RunsFinished", "RunsFailed",
	"RunDuration", "SyncAge", "LogPersistenceFailures", "AWSThrottles", "NotificationFailures", "NotificationsPending",
	"AuditChainLag", "AuditStreamPending", "AuditStreamLag",
}

var metricDimensionName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,255}$`)

// metricDimensions reads "Name=value,Name=value" (empty or unset means none).
// A name must match metricDimensionName and appear once, a value must not be
// empty or hold a comma (the separator), and there are at most 30 pairs.
// Messages never echo a value.
func (l *loader) metricDimensions(variable string) map[string]string {
	raw := l.getenv(variable)
	if raw == "" {
		return nil
	}
	pairs := strings.Split(raw, ",")
	if len(pairs) > maxMetricDimensions {
		l.fail(variable, fmt.Sprintf("allows at most %d dimensions", maxMetricDimensions))
		return nil
	}
	out := make(map[string]string, len(pairs))
	for i, pair := range pairs {
		name, value, found := strings.Cut(pair, "=")
		switch {
		case !found || value == "":
			l.fail(variable, fmt.Sprintf("entry %d must be Name=value with a non-empty value", i+1))
			return nil
		case !metricDimensionName.MatchString(name):
			l.fail(variable, fmt.Sprintf("entry %d: the name must match %s", i+1, metricDimensionName))
			return nil
		}
		if name == "_aws" || slices.Contains(MetricNames, name) {
			l.fail(variable, fmt.Sprintf("entry %d: the name %q is reserved for the metrics", i+1, name))
			return nil
		}
		if _, dup := out[name]; dup {
			l.fail(variable, fmt.Sprintf("entry %d: the name %q is given twice", i+1, name))
			return nil
		}
		out[name] = value
	}
	return out
}

func (l *loader) valueOr(variable, fallback string) string {
	if v := l.getenv(variable); v != "" {
		return v
	}
	return fallback
}

func (l *loader) logLevel(variable, fallback string) slog.Level {
	switch l.valueOr(variable, fallback) {
	case "debug":
		return slog.LevelDebug
	case "info":
		return slog.LevelInfo
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	}
	l.fail(variable, "must be one of debug, info, warn, error")
	return slog.LevelInfo
}

func (l *loader) duration(variable, fallback string) time.Duration {
	d, err := time.ParseDuration(l.valueOr(variable, fallback))
	if err != nil {
		l.fail(variable, "must be a Go duration such as 20s")
		return 0
	}
	if d <= 0 {
		l.fail(variable, "must be greater than zero")
		return 0
	}
	return d
}

// metricsInterval reads the EMF emit interval: 10s, 30s or a multiple of 60s.
// CloudWatch high-resolution metrics are queried with periods of 1, 5, 10, 30
// or a multiple of 60 seconds, and the alarms and scaling policy here use 10,
// 30 or 60, so the interval is limited to those that line up with them.
func (l *loader) metricsInterval(variable string) time.Duration {
	d, err := time.ParseDuration(l.valueOr(variable, "60s"))
	if err != nil || (d != 10*time.Second && d != 30*time.Second && (d <= 0 || d%time.Minute != 0)) {
		l.fail(variable, "must be 10s, 30s or a multiple of 60s")
		return 0
	}
	return d
}

// durationOrZero is duration, except that 0 is allowed and means "never".
func (l *loader) durationOrZero(variable, fallback string) time.Duration {
	raw := l.valueOr(variable, fallback)
	if raw == "0" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		l.fail(variable, "must be a Go duration such as 8760h, or 0 to keep forever")
		return 0
	}
	return d
}

// keyPrefix reads YUMDRAKE_VALKEY_KEY_PREFIX, shared by both services.
func (l *loader) keyPrefix() string {
	prefix := l.getenv("YUMDRAKE_VALKEY_KEY_PREFIX")
	if !keyPrefixPattern.MatchString(prefix) {
		l.fail("YUMDRAKE_VALKEY_KEY_PREFIX", "must be at most 64 letters, digits, '-', '_' or ':'")
	}
	return prefix
}

func (l *loader) positiveInt(variable, fallback string) int {
	n, err := strconv.Atoi(l.valueOr(variable, fallback))
	if err != nil || n < 1 {
		l.fail(variable, "must be a whole number of at least 1")
		return 0
	}
	return n
}

func (l *loader) intInRange(variable, fallback string, lo, hi int) int {
	n, err := strconv.Atoi(l.valueOr(variable, fallback))
	if err != nil || n < lo || n > hi {
		l.fail(variable, fmt.Sprintf("must be a whole number from %d to %d", lo, hi))
		return 0
	}
	return n
}

// trustedProxies parses a comma-separated list of IP addresses and CIDR
// prefixes; a bare address becomes a single-address prefix.
func (l *loader) trustedProxies(variable string) []netip.Prefix {
	raw := strings.TrimSpace(l.getenv(variable))
	if raw == "" {
		return nil
	}
	var out []netip.Prefix
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if prefix, err := netip.ParsePrefix(item); err == nil {
			out = append(out, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(item)
		if err != nil {
			l.fail(variable, "must be comma-separated IP addresses or CIDR prefixes")
			return nil
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out
}

func (l *loader) hostPort(variable, fallback string) string {
	value := l.valueOr(variable, fallback)
	if reason := validateHostPort(value); reason != "" {
		l.fail(variable, reason)
	}
	return value
}

// ValidateHostPort reports whether value is host:port with a numeric port in
// 1-65535. An empty host is allowed.
func ValidateHostPort(value string) error {
	if reason := validateHostPort(value); reason != "" {
		return errors.New(reason)
	}
	return nil
}

// validateHostPort returns a reason when value is not host:port with a numeric
// port in 1-65535. An empty host is allowed.
func validateHostPort(value string) string {
	_, port, err := net.SplitHostPort(value)
	if err != nil {
		return "must be host:port"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "port must be a number between 1 and 65535"
	}
	return ""
}

// validateDatabaseURL returns a reason that never contains any part of raw,
// because raw may hold a password.
func validateDatabaseURL(raw string) string {
	if raw == "" {
		return "is required"
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "is not a valid URL"
	}
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return "must use the postgres:// or postgresql:// scheme"
	}
	if u.Host == "" {
		return "must include a host"
	}
	if _, err := url.ParseQuery(u.RawQuery); err != nil {
		return "has an invalid query string"
	}
	return ""
}

// RedactURL replaces the password in raw with REDACTED, whether it is given
// as user info or as a "password" query parameter. It returns "invalid URL"
// when raw cannot be parsed, so a bad value is never echoed.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "invalid URL"
	}
	if u.User != nil {
		if _, hasPassword := u.User.Password(); hasPassword {
			u.User = url.UserPassword(u.User.Username(), redactedPassword)
		}
	}
	u.RawQuery = redactQueryPasswords(u.RawQuery)
	return u.String()
}

// redactQueryPasswords replaces the value of every "password" parameter in
// rawQuery, leaving the order and encoding of the other parameters untouched.
func redactQueryPasswords(rawQuery string) string {
	if rawQuery == "" {
		return rawQuery
	}
	pairs := strings.Split(rawQuery, "&")
	for i, pair := range pairs {
		name, _, found := strings.Cut(pair, "=")
		if !found {
			continue
		}
		if decoded, err := url.QueryUnescape(name); err == nil && decoded == "password" {
			pairs[i] = name + "=" + redactedPassword
		}
	}
	return strings.Join(pairs, "&")
}

// Scrub removes the connection URL and every form of its password from text:
// the plain password, and any mix of percent-encoded characters ("%40" or
// "%2f" for "@" or "/", "+" or "%20" for a space). Driver errors may echo any
// of these, so callers use Scrub on error text before logging or returning it.
func Scrub(text, rawURL string) string {
	if rawURL == "" {
		return text
	}
	text = strings.ReplaceAll(text, rawURL, RedactURL(rawURL))
	u, err := url.Parse(rawURL)
	if err != nil {
		return text
	}
	var passwords []string
	if u.User != nil {
		if password, ok := u.User.Password(); ok {
			passwords = append(passwords, password)
		}
	}
	passwords = append(passwords, u.Query()["password"]...)
	for _, password := range passwords {
		if password == "" {
			continue
		}
		text = passwordPattern(password).ReplaceAllLiteralString(text, redactedPassword)
	}
	return text
}

// passwordPattern matches password where each character may appear literally
// or as percent escapes of its UTF-8 bytes (any hex case), and a space may
// also appear as "+".
func passwordPattern(password string) *regexp.Regexp {
	var pattern strings.Builder
	for _, r := range password {
		var escaped strings.Builder
		for _, b := range []byte(string(r)) {
			fmt.Fprintf(&escaped, "%%(?i:%02x)", b)
		}
		alternatives := []string{regexp.QuoteMeta(string(r)), escaped.String()}
		if r == ' ' {
			alternatives = append(alternatives, `\+`)
		}
		pattern.WriteString("(?:" + strings.Join(alternatives, "|") + ")")
	}
	return regexp.MustCompile(pattern.String())
}

// workspace reads the YUMDRAKE_WORKSPACE_* settings.
func (l *loader) workspace() Workspace {
	var w Workspace
	w.Bucket = l.getenv("YUMDRAKE_WORKSPACE_BUCKET")
	if w.Bucket != "" && (!bucketNamePattern.MatchString(w.Bucket) || strings.Contains(w.Bucket, "..")) {
		l.fail("YUMDRAKE_WORKSPACE_BUCKET", "must be a valid S3 bucket name (3 to 63 lowercase letters, digits, '-' or '.')")
	}
	w.Prefix = l.getenv("YUMDRAKE_WORKSPACE_PREFIX")
	if w.Prefix != "" {
		switch {
		case w.Bucket == "":
			l.fail("YUMDRAKE_WORKSPACE_PREFIX", "needs YUMDRAKE_WORKSPACE_BUCKET to be set")
		case strings.HasPrefix(w.Prefix, "/") || strings.Contains(w.Prefix, "//") || len(w.Prefix) > 200:
			l.fail("YUMDRAKE_WORKSPACE_PREFIX", "must not start with /, contain //, or be longer than 200 characters")
		case strings.IndexFunc(w.Prefix, unicode.IsControl) >= 0:
			l.fail("YUMDRAKE_WORKSPACE_PREFIX", "must not contain control characters")
		default:
			for _, segment := range strings.Split(w.Prefix, "/") {
				if segment == ".." || segment == "." {
					l.fail("YUMDRAKE_WORKSPACE_PREFIX", `must not contain "." or ".." segments`)
				}
			}
		}
		if !strings.HasSuffix(w.Prefix, "/") {
			w.Prefix += "/"
		}
	}
	w.MaxUnpackedBytes = l.positiveInt64("YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES", "2147483648")
	w.MaxEntries = l.positiveInt("YUMDRAKE_WORKSPACE_MAX_ENTRIES", "100000")
	return w
}

func (l *loader) positiveInt64(variable, fallback string) int64 {
	n, err := strconv.ParseInt(l.valueOr(variable, fallback), 10, 64)
	if err != nil || n < 1 {
		l.fail(variable, "must be a whole number of at least 1")
		return 0
	}
	return n
}

var (
	roleARNPattern      = regexp.MustCompile(`^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]{1,512}$`)
	ecsNamePattern      = regexp.MustCompile(`^[A-Za-z0-9:/_.-]{1,1000}$`)
	logGroupPattern     = regexp.MustCompile(`^[A-Za-z0-9_/.#-]{1,512}$`)
	networkIDPattern    = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	capacityNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
)

// runCode reads the YUMDRAKE_RUN_CODE_* settings. Every one is optional here:
// a runner that never runs code needs none, and a job with a run-code step
// fails its plan with "run-code is configured" when one is missing.
func (l *loader) runCode() RunCode {
	var r RunCode
	r.Cluster = l.getenv("YUMDRAKE_RUN_CODE_CLUSTER")
	if r.Cluster != "" && !ecsNamePattern.MatchString(r.Cluster) {
		l.fail("YUMDRAKE_RUN_CODE_CLUSTER", "must be a cluster name or ARN")
	}
	r.Subnets = l.idList("YUMDRAKE_RUN_CODE_SUBNETS")
	r.SecurityGroups = l.idList("YUMDRAKE_RUN_CODE_SECURITY_GROUPS")
	switch raw := l.valueOr("YUMDRAKE_RUN_CODE_ASSIGN_PUBLIC_IP", "false"); raw {
	case "true":
		r.AssignPublicIP = true
	case "false":
	default:
		l.fail("YUMDRAKE_RUN_CODE_ASSIGN_PUBLIC_IP", `must be "true" or "false"`)
	}
	r.ExecutionRoleARN = l.roleARN("YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN")
	r.TaskRoleARN = l.roleARN("YUMDRAKE_RUN_CODE_TASK_ROLE_ARN")
	r.LogGroup = l.getenv("YUMDRAKE_RUN_CODE_LOG_GROUP")
	if r.LogGroup != "" && !logGroupPattern.MatchString(r.LogGroup) {
		l.fail("YUMDRAKE_RUN_CODE_LOG_GROUP", "must be a CloudWatch Logs group name")
	}
	r.CapacityProvider = l.valueOr("YUMDRAKE_RUN_CODE_CAPACITY_PROVIDER", "FARGATE_SPOT")
	if !capacityNamePattern.MatchString(r.CapacityProvider) {
		l.fail("YUMDRAKE_RUN_CODE_CAPACITY_PROVIDER", "must be a capacity provider name such as FARGATE_SPOT or FARGATE")
	}
	r.CPUArchitecture = l.valueOr("YUMDRAKE_RUN_CODE_CPU_ARCHITECTURE", "X86_64")
	if r.CPUArchitecture != "X86_64" && r.CPUArchitecture != "ARM64" {
		l.fail("YUMDRAKE_RUN_CODE_CPU_ARCHITECTURE", "must be X86_64 or ARM64")
	}
	if raw := l.getenv("YUMDRAKE_RUN_CODE_S3_ENDPOINT"); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			l.fail("YUMDRAKE_RUN_CODE_S3_ENDPOINT", "must be an http or https address without user info")
		} else {
			r.PresignEndpoint = strings.TrimRight(raw, "/")
		}
	}
	return r
}

var (
	secretsAccountPattern = regexp.MustCompile(`^[0-9]{12}$`)
	secretsPrefixPattern  = regexp.MustCompile(`^[A-Za-z0-9_+=.@-]+(?:/[A-Za-z0-9_+=.@-]+)*/$`)
)

// jobSecrets reads the account and the name prefix of secret references. The
// prefix * allows any secret name in the account.
func (l *loader) jobSecrets() (account, prefix string) {
	account = l.getenv("YUMDRAKE_SECRETS_ACCOUNT")
	if account != "" && !secretsAccountPattern.MatchString(account) {
		l.fail("YUMDRAKE_SECRETS_ACCOUNT", "must be a 12 digit AWS account id")
	}
	prefix = l.valueOr("YUMDRAKE_SECRETS_PREFIX", "yumdrake-jobs/")
	if prefix != "*" && !secretsPrefixPattern.MatchString(prefix) {
		l.fail("YUMDRAKE_SECRETS_PREFIX", "must be * (any secret name) or a Secrets Manager name prefix that ends with /, such as yumdrake-jobs/")
	}
	return account, prefix
}

// idList reads a comma separated list of subnet or security group ids.
func (l *loader) idList(variable string) []string {
	var ids []string
	for _, item := range strings.Split(l.getenv(variable), ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if !networkIDPattern.MatchString(item) {
			l.fail(variable, "must be a comma separated list of ids such as subnet-0abc")
			return nil
		}
		ids = append(ids, item)
	}
	return ids
}

func (l *loader) roleARN(variable string) string {
	value := l.getenv(variable)
	if value != "" && !roleARNPattern.MatchString(value) {
		l.fail(variable, "must be an IAM role ARN")
		return ""
	}
	return value
}
