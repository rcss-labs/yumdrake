package notify

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/safenet"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

const grafanaTestToken = "glsa_token-secret-value-0123456789" //nolint:gosec // a fake token for tests

type grafanaCall struct {
	method string
	path   string
	header http.Header
	body   []byte
}

// grafanaServer is an https Grafana that records the last call and answers status.
type grafanaServer struct {
	*httptest.Server
	status   int
	location string
	calls    int
	last     grafanaCall
}

func newGrafanaServer(t *testing.T, status int) *grafanaServer {
	t.Helper()
	g := &grafanaServer{status: status}
	g.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.calls++
		body, _ := io.ReadAll(r.Body)
		g.last = grafanaCall{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: body}
		if g.location != "" {
			w.Header().Set("Location", g.location)
		}
		w.WriteHeader(g.status)
	}))
	t.Cleanup(g.Close)
	return g
}

// url is the server's address under a name the test lookup resolves.
func (g *grafanaServer) url(path string) string {
	return "https://example.com:" + g.URL[strings.LastIndex(g.URL, ":")+1:] + path
}

func (g *grafanaServer) sink() GrafanaSink {
	pool := x509.NewCertPool()
	pool.AddCert(g.Certificate())
	return GrafanaSink{
		Secret: func(context.Context, string) (string, error) { return grafanaTestToken, nil },
		Network: safenet.Network{AllowLoopback: true, Lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}},
		Timeout:   2 * time.Second,
		tlsConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}
}

func grafanaTestRow(url string) MarkerRow {
	return MarkerRow{
		Target: MarkerTargetGrafana,
		Marker: Marker{
			Service: "api", Environment: "prod", Version: "1.4.2", JobID: "deploy-api", RunID: 45,
			RunURL: "https://yd.example/runs/45", At: time.Date(2026, 12, 12, 9, 30, 0, 123000000, time.UTC),
		},
		Grafana: &spec.Grafana{URL: url, Secret: "grafana_token"}, //nolint:gosec // a secret name, not a credential
	}
}

func decodeGrafanaBody(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("body is not JSON: %v\n%s", err, raw)
	}
	return got
}

func requireMarkerError(t *testing.T, err error, code string, permanent bool) *MarkerError {
	t.Helper()
	var me *MarkerError
	if !errors.As(err, &me) {
		t.Fatalf("error = %v, want a *MarkerError", err)
	}
	if me.Code != code || me.Permanent != permanent {
		t.Errorf("error = {Code %q, Permanent %v, Detail %q}, want code %q permanent %v", me.Code, me.Permanent, me.Detail, code, permanent)
	}
	return me
}

func TestGrafanaSinkPostsTheAnnotation(t *testing.T) {
	g := newGrafanaServer(t, http.StatusOK)
	row := grafanaTestRow(g.url(""))
	sink := g.sink()
	sink.Secret = func(_ context.Context, name string) (string, error) {
		if name != "grafana_token" {
			t.Errorf("Secret asked for %q, want the row's secret name", name)
		}
		return grafanaTestToken, nil
	}
	if err := sink.Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v, want nil", err)
	}
	if g.last.method != http.MethodPost || g.last.path != "/api/annotations" {
		t.Errorf("request = %s %s, want POST /api/annotations", g.last.method, g.last.path)
	}
	if got := g.last.header.Get("Authorization"); got != "Bearer "+grafanaTestToken {
		t.Errorf("Authorization = %q", got)
	}
	if got := g.last.header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := g.last.header.Get("User-Agent"); got != "yumdrake-marker" {
		t.Errorf("User-Agent = %q", got)
	}
	got := decodeGrafanaBody(t, g.last.body)
	if got["time"] != float64(row.Marker.At.UnixMilli()) || got["text"] != row.Marker.Title() {
		t.Errorf("body = %s", g.last.body)
	}
	wantTags := []any{"yumdrake", "deploy", "service:api", "env:prod", "version:1.4.2"}
	if tags, _ := got["tags"].([]any); len(tags) != len(wantTags) {
		t.Errorf("tags = %v, want %v", got["tags"], wantTags)
	} else {
		for i := range wantTags {
			if tags[i] != wantTags[i] {
				t.Errorf("tags = %v, want %v", got["tags"], wantTags)
			}
		}
	}
	if _, has := got["dashboardUID"]; has {
		t.Errorf("body has a dashboardUID without one set: %s", g.last.body)
	}
}

func TestGrafanaSinkSetsTheDashboardUID(t *testing.T) {
	g := newGrafanaServer(t, http.StatusOK)
	row := grafanaTestRow(g.url(""))
	row.Grafana.DashboardUID = "abc_123-x"
	if err := g.sink().Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v", err)
	}
	if got := decodeGrafanaBody(t, g.last.body); got["dashboardUID"] != "abc_123-x" {
		t.Errorf("body = %s", g.last.body)
	}
}

func TestGrafanaSinkOmitsTheVersionTagWhenUnknown(t *testing.T) {
	g := newGrafanaServer(t, http.StatusOK)
	row := grafanaTestRow(g.url(""))
	row.Marker.Version = ""
	if err := g.sink().Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v", err)
	}
	tags, _ := decodeGrafanaBody(t, g.last.body)["tags"].([]any)
	if len(tags) != 4 {
		t.Fatalf("tags = %v, want 4", tags)
	}
	for _, tag := range tags {
		if strings.HasPrefix(tag.(string), "version:") {
			t.Errorf("tags = %v, want no version tag", tags)
		}
	}
}

func TestGrafanaSinkMarksARestore(t *testing.T) {
	g := newGrafanaServer(t, http.StatusOK)
	row := grafanaTestRow(g.url(""))
	row.Marker.Restore = true
	if err := g.sink().Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v", err)
	}
	got := decodeGrafanaBody(t, g.last.body)
	tags, _ := got["tags"].([]any)
	if len(tags) < 2 || tags[1] != "restore" || !strings.HasPrefix(got["text"].(string), "Restore api") {
		t.Errorf("body = %s", g.last.body)
	}
}

func TestGrafanaSinkKeepsTheURLPath(t *testing.T) {
	g := newGrafanaServer(t, http.StatusOK)
	if err := g.sink().Send(context.Background(), grafanaTestRow(g.url("/grafana/"))); err != nil {
		t.Fatalf("Send() = %v", err)
	}
	if g.last.path != "/grafana/api/annotations" {
		t.Errorf("path = %q, want /grafana/api/annotations", g.last.path)
	}
}

func TestGrafanaSinkMapsStatuses(t *testing.T) {
	tests := []struct {
		status    int
		wantNil   bool
		code      string
		permanent bool
	}{
		{status: 200, wantNil: true},
		{status: 204, wantNil: true},
		{status: 301, code: "HTTP 301", permanent: true},
		{status: 400, code: "HTTP 400", permanent: true},
		{status: 401, code: "HTTP 401", permanent: true},
		{status: 403, code: "HTTP 403", permanent: true},
		{status: 404, code: "HTTP 404", permanent: true},
		{status: 413, code: "HTTP 413", permanent: true},
		{status: 422, code: "HTTP 422", permanent: true},
		{status: 408, code: "HTTP 408"},
		{status: 429, code: "HTTP 429"},
		{status: 500, code: "HTTP 500"},
		{status: 503, code: "HTTP 503"},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			g := newGrafanaServer(t, tt.status)
			err := g.sink().Send(context.Background(), grafanaTestRow(g.url("")))
			if tt.wantNil {
				if err != nil {
					t.Fatalf("Send() = %v, want nil", err)
				}
				return
			}
			_ = requireMarkerError(t, err, tt.code, tt.permanent)
		})
	}
}

func TestGrafanaSinkSecretFailures(t *testing.T) {
	tests := []struct {
		name   string
		secret func(context.Context, string) (string, error)
	}{
		{"no source", nil},
		{"source fails", func(context.Context, string) (string, error) { return "", errors.New("not found") }},
		{"empty value", func(context.Context, string) (string, error) { return "", nil }},
		{"hangs", func(ctx context.Context, _ string) (string, error) { <-ctx.Done(); return "", ctx.Err() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := newGrafanaServer(t, http.StatusOK)
			sink := g.sink()
			sink.Secret = tt.secret
			sink.Timeout = 100 * time.Millisecond
			err := sink.Send(context.Background(), grafanaTestRow(g.url("")))
			_ = requireMarkerError(t, err, "could not read the token", false)
			if g.calls != 0 {
				t.Errorf("Grafana was called %d times without a token", g.calls)
			}
		})
	}
}

func TestGrafanaSinkRefusesAPrivateAddress(t *testing.T) {
	g := newGrafanaServer(t, http.StatusOK)
	sink := g.sink()
	sink.Network = safenet.Network{Lookup: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
	}}
	err := sink.Send(context.Background(), grafanaTestRow(g.url("")))
	_ = requireMarkerError(t, err, "could not reach Grafana", true)
	if g.calls != 0 {
		t.Errorf("Grafana was called %d times", g.calls)
	}
}

func TestGrafanaSinkRefusesARefusedURL(t *testing.T) {
	g := newGrafanaServer(t, http.StatusOK)
	for _, url := range []string{"http://example.com", "https://localhost", "https://example.com/?a=b", "https://example.com/#x", "https://example.com/?", "https://u:p@example.com"} {
		t.Run(url, func(t *testing.T) {
			err := g.sink().Send(context.Background(), grafanaTestRow(url))
			me := requireMarkerError(t, err, "could not reach Grafana", true)
			if !strings.HasPrefix(me.Detail, "address refused: ") {
				t.Errorf("Detail = %q", me.Detail)
			}
		})
	}
	if g.calls != 0 {
		t.Errorf("Grafana was called %d times", g.calls)
	}
}

func TestGrafanaSinkDoesNotFollowRedirects(t *testing.T) {
	g := newGrafanaServer(t, http.StatusFound)
	g.location = "https://example.com/elsewhere"
	err := g.sink().Send(context.Background(), grafanaTestRow(g.url("")))
	_ = requireMarkerError(t, err, "HTTP 302", true)
	if g.calls != 1 {
		t.Errorf("Grafana was called %d times, want 1", g.calls)
	}
}

func TestGrafanaSinkNeverPutsTheTokenInAnError(t *testing.T) {
	g := newGrafanaServer(t, http.StatusInternalServerError)
	sink := g.sink()
	// The secret source's own error could echo anything; the token is the value read.
	checks := map[string]error{
		"status": sink.Send(context.Background(), grafanaTestRow(g.url(""))),
	}
	g.Close()
	checks["connect"] = sink.Send(context.Background(), grafanaTestRow(g.url("")))
	sink.Secret = func(context.Context, string) (string, error) { return grafanaTestToken, nil }
	checks["refused"] = sink.Send(context.Background(), grafanaTestRow("http://example.com"))
	for name, err := range checks {
		if err == nil {
			t.Errorf("%s: want an error", name)
			continue
		}
		var me *MarkerError
		if !errors.As(err, &me) {
			t.Errorf("%s: error = %v", name, err)
			continue
		}
		if strings.Contains(me.Code, grafanaTestToken) || strings.Contains(me.Detail, grafanaTestToken) || strings.Contains(me.Error(), grafanaTestToken) {
			t.Errorf("%s: the token is in the error: %+v", name, me)
		}
	}
}

func TestGrafanaSinkRowWithoutBlockIsPermanent(t *testing.T) {
	err := GrafanaSink{}.Send(context.Background(), MarkerRow{Target: MarkerTargetGrafana})
	_ = requireMarkerError(t, err, "bad marker", true)
}
