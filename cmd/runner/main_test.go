package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/app"
	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/secrets"
)

func TestFakeOptionsTakeTheConfiguredTimes(t *testing.T) {
	opts, err := fakeOptions(config.Runner{FakeStepTime: 300 * time.Millisecond, FakeSlowFor: 8 * time.Second})
	if err != nil {
		t.Fatalf("fakeOptions() error = %v", err)
	}
	if opts.StepTime != 300*time.Millisecond || opts.SlowFor != 8*time.Second {
		t.Errorf("times = %v, %v; want 300ms, 8s", opts.StepTime, opts.SlowFor)
	}
	if opts.World == nil {
		t.Error("World is nil without a world dir")
	}
}

func TestFakeOptionsReportAWorldError(t *testing.T) {
	if _, err := fakeOptions(config.Runner{FakeWorldDir: "rel", FakeStepTime: time.Second, FakeSlowFor: time.Second}); err == nil {
		t.Error("a relative world dir gave no error")
	}
}

func TestLocalDeployPublicKeyPrintsThePublicKeyOfTheRunnerKey(t *testing.T) {
	runnerKey := bytes.Repeat([]byte{9}, 32)
	env := map[string]string{"YUMDRAKE_LOCAL_RUNNER_SECRET_KEY": base64.StdEncoding.EncodeToString(runnerKey)}
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"runner", "local-deploy-public-key"}, func(k string) string { return env[k] }, &stdout, &stderr)
	if code != app.ExitOK {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}
	want, err := secrets.DeployPublicKey(runnerKey)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(stdout.String()); got != base64.StdEncoding.EncodeToString(want) {
		t.Errorf("printed %q, want the base64 public key", got)
	}
	if strings.Contains(stdout.String(), env["YUMDRAKE_LOCAL_RUNNER_SECRET_KEY"]) || stderr.Len() != 0 {
		t.Errorf("output carries the secret or noise: %q / %q", stdout.String(), stderr.String())
	}
}

func TestLocalDeployPublicKeyRefusesAMissingOrBadKey(t *testing.T) {
	for name, value := range map[string]string{"missing": "", "not base64": "not base64 !!", "wrong length": "c2hvcnQ="} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{"YUMDRAKE_LOCAL_RUNNER_SECRET_KEY": value}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"runner", "local-deploy-public-key"}, func(k string) string { return env[k] }, &stdout, &stderr)
			if code != app.ExitUsage || stdout.Len() != 0 || !strings.Contains(stderr.String(), "YUMDRAKE_LOCAL_RUNNER_SECRET_KEY") {
				t.Errorf("code = %d, stdout = %q, stderr = %q; want a usage error naming the variable", code, stdout.String(), stderr.String())
			}
		})
	}
}
