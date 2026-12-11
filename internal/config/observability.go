package config

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultMetricsAddr    = ":9464"
	minMetricsTokenChars  = 32
	maxTraceHeaders       = 32
	maxResourceAttributes = 64
	defaultOTLPTimeout    = 10 * time.Second
	maxOTLPTimeoutMillis  = 60000
)

var httpTokenPattern = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")

// MetricsExport says which metric outputs the orchestrator runs.
type MetricsExport struct{ EMF, Prometheus bool }

// Traces is the span export of one service (YUMDRAKE_TRACES and OTEL_*).
type Traces struct {
	Enabled            bool
	Endpoint           string // the full URL spans are posted to
	Headers            map[string]Secret
	Timeout            time.Duration
	Gzip               bool
	SampleRatio        float64 // 0 to 1
	ServiceName        string
	ResourceAttributes map[string]string
}

// metricsExport reads the comma-separated list of outputs in variable. Every
// item must be "emf" or "prometheus", with no spaces, no empty item and no
// repeat. Messages never echo the value.
func (l *loader) metricsExport(variable string) MetricsExport {
	raw := l.getenv(variable)
	if raw == "" {
		return MetricsExport{}
	}
	var out MetricsExport
	for _, item := range strings.Split(raw, ",") {
		switch {
		case item == "emf" && !out.EMF:
			out.EMF = true
		case item == "prometheus" && !out.Prometheus:
			out.Prometheus = true
		default:
			l.fail(variable, `must be empty or a comma-separated list of "emf" and "prometheus"`)
			return MetricsExport{}
		}
	}
	return out
}

// metricsListener reads the address and token of /metrics. Both are read only
// with prometheus in YUMDRAKE_METRICS; a token without it is refused.
func (l *loader) metricsListener(cfg *Orchestrator) {
	token := l.getenv("YUMDRAKE_METRICS_TOKEN")
	if !cfg.Metrics.Prometheus {
		if token != "" {
			l.fail("YUMDRAKE_METRICS_TOKEN", "needs prometheus in YUMDRAKE_METRICS")
		}
		return
	}

	cfg.MetricsAddr = l.valueOr("YUMDRAKE_METRICS_ADDR", defaultMetricsAddr)
	if reason := validateHostPort(cfg.MetricsAddr); reason != "" {
		l.fail("YUMDRAKE_METRICS_ADDR", reason)
	} else if apiPort, ok := portNumber(cfg.HTTPAddr); ok {
		if metricsPort, _ := portNumber(cfg.MetricsAddr); metricsPort == apiPort {
			l.fail("YUMDRAKE_METRICS_ADDR", "must not use the port of YUMDRAKE_HTTP_ADDR")
		}
	}

	if token != "" {
		l.refusePlaceholder("YUMDRAKE_METRICS_TOKEN", token)
		if utf8.RuneCountInString(token) < minMetricsTokenChars {
			l.fail("YUMDRAKE_METRICS_TOKEN", "must be at least 32 characters")
		}
		cfg.MetricsToken = Secret(token)
	}
}

// portNumber returns the port of a host:port address.
func portNumber(addr string) (int, bool) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(port)
	return n, err == nil
}

// traces reads the trace export settings of service. Nothing else is read
// unless YUMDRAKE_TRACES is "otlp" and OTEL_SDK_DISABLED is not "true".
func (l *loader) traces(service string) Traces {
	switch l.getenv("YUMDRAKE_TRACES") {
	case "":
		return Traces{}
	case "otlp":
	default:
		l.fail("YUMDRAKE_TRACES", `must be "" or "otlp"`)
		return Traces{}
	}
	if l.getenv("OTEL_SDK_DISABLED") == "true" {
		return Traces{}
	}

	var t Traces
	t.Enabled = true
	t.Endpoint = l.otlpEndpoint()
	l.otlpProtocol()
	t.Headers = l.otlpHeaders(t.Endpoint)
	t.Timeout = l.otlpTimeout()
	t.Gzip = l.otlpGzip()
	t.SampleRatio = l.otlpSampleRatio()
	t.ServiceName = l.valueOr("OTEL_SERVICE_NAME", "yumdrake-"+service)
	t.ResourceAttributes = l.resourceAttributes("OTEL_RESOURCE_ATTRIBUTES")
	return t
}

// otlpSetting returns the trace-specific variable and its value when it is
// set, otherwise the shared one and its value. The name is the one read, so a
// message names it.
func (l *loader) otlpSetting(tracesVariable, sharedVariable string) (variable, value string) {
	if raw := l.getenv(tracesVariable); raw != "" {
		return tracesVariable, raw
	}
	return sharedVariable, l.getenv(sharedVariable)
}

// otlpEndpoint returns the URL spans are posted to. The general endpoint gets
// /v1/traces appended; the traces endpoint is used as it is.
func (l *loader) otlpEndpoint() string {
	if raw := l.getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"); raw != "" {
		l.checkOTLPURL("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", raw)
		return raw
	}
	raw := l.getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if raw == "" {
		l.fail("YUMDRAKE_TRACES", "needs OTEL_EXPORTER_OTLP_ENDPOINT or OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
		return ""
	}
	endpoint := strings.TrimRight(raw, "/") + "/v1/traces"
	l.checkOTLPURL("OTEL_EXPORTER_OTLP_ENDPOINT", endpoint)
	return endpoint
}

// checkOTLPURL refuses a URL that is not absolute http or https with a host,
// or that carries user info, a query or a fragment. The URL is never echoed.
func (l *loader) checkOTLPURL(variable, raw string) {
	u, err := url.Parse(raw)
	switch {
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "":
		l.fail(variable, "must be an absolute http or https URL with a host")
	case u.User != nil:
		l.fail(variable, "must not contain user info")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "":
		l.fail(variable, "must not contain a query or a fragment")
	}
}

func (l *loader) otlpProtocol() {
	variable, raw := l.otlpSetting("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "OTEL_EXPORTER_OTLP_PROTOCOL")
	switch raw {
	case "", "http/json":
	default:
		l.fail(variable, "only http/json is supported; send to an OTLP/HTTP receiver (port 4318), for example an OpenTelemetry Collector")
	}
}

// otlpHeaders reads name=value pairs, values percent-decoded, held as secrets.
// With any header the endpoint must be https, or http on a loopback host.
func (l *loader) otlpHeaders(endpoint string) map[string]Secret {
	variable, raw := l.otlpSetting("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "OTEL_EXPORTER_OTLP_HEADERS")
	if raw == "" {
		return nil
	}
	pairs := strings.Split(raw, ",")
	if len(pairs) > maxTraceHeaders {
		l.fail(variable, fmt.Sprintf("allows at most %d headers", maxTraceHeaders))
		return nil
	}
	out := make(map[string]Secret, len(pairs))
	for i, pair := range pairs {
		name, value, found := strings.Cut(pair, "=")
		if !found || !httpTokenPattern.MatchString(name) {
			l.fail(variable, fmt.Sprintf("entry %d must be name=value, and the name must be an HTTP token", i+1))
			return nil
		}
		decoded, err := url.PathUnescape(value)
		if err != nil {
			l.fail(variable, fmt.Sprintf("entry %d: the value is not percent-encoded correctly", i+1))
			return nil
		}
		if _, dup := out[name]; dup {
			l.fail(variable, fmt.Sprintf("entry %d: the name %q is given twice", i+1, name))
			return nil
		}
		out[name] = Secret(decoded)
	}
	if u, err := url.Parse(endpoint); err == nil && endpoint != "" && !secureOTLPHeaderEndpoint(u) {
		l.fail(variable, "needs an https endpoint, or http on localhost, 127.0.0.1 or ::1, when headers are set")
	}
	return out
}

func secureOTLPHeaderEndpoint(u *url.URL) bool {
	switch u.Scheme {
	case "https":
		return true
	case "http":
		switch u.Hostname() {
		case "localhost", "127.0.0.1", "::1":
			return true
		}
	}
	return false
}

// otlpTimeout reads whole milliseconds from 1 to 60000, default 10s.
func (l *loader) otlpTimeout() time.Duration {
	variable, raw := l.otlpSetting("OTEL_EXPORTER_OTLP_TRACES_TIMEOUT", "OTEL_EXPORTER_OTLP_TIMEOUT")
	if raw == "" {
		return defaultOTLPTimeout
	}
	ms, err := strconv.Atoi(raw)
	if err != nil || ms < 1 || ms > maxOTLPTimeoutMillis {
		l.fail(variable, fmt.Sprintf("must be whole milliseconds from 1 to %d", maxOTLPTimeoutMillis))
		return defaultOTLPTimeout
	}
	return time.Duration(ms) * time.Millisecond
}

func (l *loader) otlpGzip() bool {
	variable, raw := l.otlpSetting("OTEL_EXPORTER_OTLP_TRACES_COMPRESSION", "OTEL_EXPORTER_OTLP_COMPRESSION")
	switch raw {
	case "", "none":
		return false
	case "gzip":
		return true
	default:
		l.fail(variable, `must be "none" or "gzip"`)
		return false
	}
}

// otlpSampleRatio maps OTEL_TRACES_SAMPLER to a ratio from 0 to 1.
func (l *loader) otlpSampleRatio() float64 {
	switch name := l.getenv("OTEL_TRACES_SAMPLER"); name {
	case "", "always_on", "parentbased_always_on":
		return 1
	case "always_off", "parentbased_always_off":
		return 0
	case "traceidratio", "parentbased_traceidratio":
		raw := l.valueOr("OTEL_TRACES_SAMPLER_ARG", "1")
		ratio, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(ratio >= 0 && ratio <= 1) {
			l.fail("OTEL_TRACES_SAMPLER_ARG", "must be a number from 0 to 1")
			return 0
		}
		return ratio
	default:
		l.fail("OTEL_TRACES_SAMPLER", "must be one of always_on, always_off, parentbased_always_on, parentbased_always_off, traceidratio, parentbased_traceidratio")
		return 0
	}
}

// resourceAttributes reads key=value pairs, values percent-decoded.
func (l *loader) resourceAttributes(variable string) map[string]string {
	raw := l.getenv(variable)
	if raw == "" {
		return nil
	}
	pairs := strings.Split(raw, ",")
	if len(pairs) > maxResourceAttributes {
		l.fail(variable, fmt.Sprintf("allows at most %d attributes", maxResourceAttributes))
		return nil
	}
	out := make(map[string]string, len(pairs))
	for i, pair := range pairs {
		key, value, found := strings.Cut(pair, "=")
		if !found || key == "" {
			l.fail(variable, fmt.Sprintf("entry %d must be key=value with a non-empty key", i+1))
			return nil
		}
		decoded, err := url.PathUnescape(value)
		if err != nil {
			l.fail(variable, fmt.Sprintf("entry %d: the value is not percent-encoded correctly", i+1))
			return nil
		}
		if _, dup := out[key]; dup {
			l.fail(variable, fmt.Sprintf("entry %d: the key %q is given twice", i+1, key))
			return nil
		}
		out[key] = decoded
	}
	return out
}
