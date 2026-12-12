package config

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	auditWebhookSecret = "test-audit-webhook-secret-0123456789abcdef" //nolint:gosec // test value
	auditWebhookURL    = "https://audit.example.com/hook"
)

func auditEnv(extra map[string]string) func(string) string {
	env := requiredEnv()
	for k, v := range extra {
		env[k] = v
	}
	return envFrom(env)
}

func TestLoadOrchestratorAuditStreamDefaults(t *testing.T) {
	cfg, err := LoadOrchestrator(auditEnv(nil))
	if err != nil {
		t.Fatalf("LoadOrchestrator() error = %v", err)
	}
	want := AuditStream{Interval: 5 * time.Second}
	if cfg.AuditStream != want {
		t.Errorf("AuditStream = %+v, want %+v", cfg.AuditStream, want)
	}
}

func TestLoadOrchestratorAuditStreamTargets(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want AuditStream
	}{
		{
			"s3 with the defaults for prefix and lock mode",
			map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "yd-audit-test"},
			AuditStream{S3Bucket: "yd-audit-test", S3Prefix: "audit/", S3LockMode: "COMPLIANCE", Interval: 5 * time.Second},
		},
		{
			"s3 fully set",
			map[string]string{
				"YUMDRAKE_AUDIT_S3_BUCKET":         "yd-audit-test",
				"YUMDRAKE_AUDIT_S3_PREFIX":         "team/audit/",
				"YUMDRAKE_AUDIT_S3_RETENTION_DAYS": "30",
				"YUMDRAKE_AUDIT_S3_LOCK_MODE":      "GOVERNANCE",
			},
			AuditStream{S3Bucket: "yd-audit-test", S3Prefix: "team/audit/", S3Retention: 30 * 24 * time.Hour, S3LockMode: "GOVERNANCE", Interval: 5 * time.Second},
		},
		{
			"cloudwatch with the default stream",
			map[string]string{"YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP": "/yd-audit/prod"},
			AuditStream{CloudWatchLogGroup: "/yd-audit/prod", CloudWatchLogStream: "yumdrake-audit", Interval: 5 * time.Second},
		},
		{
			"cloudwatch with its own stream",
			map[string]string{"YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP": "audit#prod", "YUMDRAKE_AUDIT_CLOUDWATCH_LOG_STREAM": "stream a-b_c.d"},
			AuditStream{CloudWatchLogGroup: "audit#prod", CloudWatchLogStream: "stream a-b_c.d", Interval: 5 * time.Second},
		},
		{
			"webhook with its secret",
			map[string]string{"YUMDRAKE_AUDIT_WEBHOOK_URL": auditWebhookURL, "YUMDRAKE_AUDIT_WEBHOOK_SECRET": auditWebhookSecret},
			AuditStream{WebhookURL: auditWebhookURL, WebhookSecret: Secret(auditWebhookSecret), Interval: 5 * time.Second},
		},
		{
			"interval at its lower bound",
			map[string]string{"YUMDRAKE_AUDIT_STREAM_INTERVAL": "1s"},
			AuditStream{Interval: time.Second},
		},
		{
			"interval at its upper bound",
			map[string]string{"YUMDRAKE_AUDIT_STREAM_INTERVAL": "5m"},
			AuditStream{Interval: 5 * time.Minute},
		},
		{
			"all three targets",
			map[string]string{
				"YUMDRAKE_AUDIT_S3_BUCKET":            "yd-audit-test",
				"YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP": "/yd-audit/prod",
				"YUMDRAKE_AUDIT_WEBHOOK_URL":          auditWebhookURL,
				"YUMDRAKE_AUDIT_WEBHOOK_SECRET":       auditWebhookSecret,
			},
			AuditStream{
				S3Bucket:            "yd-audit-test",
				S3Prefix:            "audit/",
				S3LockMode:          "COMPLIANCE",
				CloudWatchLogGroup:  "/yd-audit/prod",
				CloudWatchLogStream: "yumdrake-audit",
				WebhookURL:          auditWebhookURL,
				WebhookSecret:       Secret(auditWebhookSecret),
				Interval:            5 * time.Second,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadOrchestrator(auditEnv(tc.env))
			if err != nil {
				t.Fatalf("LoadOrchestrator() error = %v", err)
			}
			if cfg.AuditStream != tc.want {
				t.Errorf("AuditStream = %+v, want %+v", cfg.AuditStream, tc.want)
			}
		})
	}
}

func TestLoadOrchestratorRejectsBadAuditStreamSettings(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		// want is a substring of the error; leak, when set, must not appear in it.
		want, leak string
	}{
		{"bucket with capitals", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "Audit_Bucket"}, "config: YUMDRAKE_AUDIT_S3_BUCKET:", ""},
		{"bucket too short", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "ab"}, "config: YUMDRAKE_AUDIT_S3_BUCKET:", ""},
		{"bucket with a double dot", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "audit..bucket"}, "config: YUMDRAKE_AUDIT_S3_BUCKET:", ""},
		{"prefix without a bucket", map[string]string{"YUMDRAKE_AUDIT_S3_PREFIX": "team/"}, "config: YUMDRAKE_AUDIT_S3_PREFIX: needs YUMDRAKE_AUDIT_S3_BUCKET", ""},
		{"prefix starts with a slash", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "yd-audit-test", "YUMDRAKE_AUDIT_S3_PREFIX": "/audit/"}, "config: YUMDRAKE_AUDIT_S3_PREFIX:", ""},
		{"prefix without a trailing slash", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "yd-audit-test", "YUMDRAKE_AUDIT_S3_PREFIX": "audit"}, "config: YUMDRAKE_AUDIT_S3_PREFIX:", ""},
		{"prefix longer than 512 bytes", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "yd-audit-test", "YUMDRAKE_AUDIT_S3_PREFIX": strings.Repeat("a", 512) + "/"}, "config: YUMDRAKE_AUDIT_S3_PREFIX:", ""},
		{"retention below zero", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "yd-audit-test", "YUMDRAKE_AUDIT_S3_RETENTION_DAYS": "-1"}, "config: YUMDRAKE_AUDIT_S3_RETENTION_DAYS:", ""},
		{"retention above 36500", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "yd-audit-test", "YUMDRAKE_AUDIT_S3_RETENTION_DAYS": "36501"}, "config: YUMDRAKE_AUDIT_S3_RETENTION_DAYS:", ""},
		{"retention not a number", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "yd-audit-test", "YUMDRAKE_AUDIT_S3_RETENTION_DAYS": "thirty"}, "config: YUMDRAKE_AUDIT_S3_RETENTION_DAYS:", ""},
		{"retention without a bucket", map[string]string{"YUMDRAKE_AUDIT_S3_RETENTION_DAYS": "30"}, "config: YUMDRAKE_AUDIT_S3_RETENTION_DAYS: needs YUMDRAKE_AUDIT_S3_BUCKET", ""},
		{"unknown lock mode", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "yd-audit-test", "YUMDRAKE_AUDIT_S3_RETENTION_DAYS": "30", "YUMDRAKE_AUDIT_S3_LOCK_MODE": "SOFT"}, "config: YUMDRAKE_AUDIT_S3_LOCK_MODE:", ""},
		{"lock mode without retention", map[string]string{"YUMDRAKE_AUDIT_S3_BUCKET": "yd-audit-test", "YUMDRAKE_AUDIT_S3_LOCK_MODE": "GOVERNANCE"}, "config: YUMDRAKE_AUDIT_S3_LOCK_MODE: needs YUMDRAKE_AUDIT_S3_RETENTION_DAYS", ""},
		{"lock mode without a bucket", map[string]string{"YUMDRAKE_AUDIT_S3_LOCK_MODE": "GOVERNANCE"}, "config: YUMDRAKE_AUDIT_S3_LOCK_MODE: needs YUMDRAKE_AUDIT_S3_BUCKET", ""},
		{"cloudwatch group with a space", map[string]string{"YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP": "bad group"}, "config: YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP:", ""},
		{"cloudwatch group longer than 512", map[string]string{"YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP": strings.Repeat("g", 513)}, "config: YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP:", ""},
		{"cloudwatch stream without a group", map[string]string{"YUMDRAKE_AUDIT_CLOUDWATCH_LOG_STREAM": "stream"}, "config: YUMDRAKE_AUDIT_CLOUDWATCH_LOG_STREAM: needs YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP", ""},
		{"cloudwatch stream with a colon", map[string]string{"YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP": "/yd-audit/prod", "YUMDRAKE_AUDIT_CLOUDWATCH_LOG_STREAM": "a:b"}, "config: YUMDRAKE_AUDIT_CLOUDWATCH_LOG_STREAM:", ""},
		{"webhook url with ftp", map[string]string{"YUMDRAKE_AUDIT_WEBHOOK_URL": "ftp://audit.example.com/hook", "YUMDRAKE_AUDIT_WEBHOOK_SECRET": auditWebhookSecret}, "config: YUMDRAKE_AUDIT_WEBHOOK_URL: must use the http:// or https:// scheme", ""},
		{"webhook url without a host", map[string]string{"YUMDRAKE_AUDIT_WEBHOOK_URL": "https:///hook", "YUMDRAKE_AUDIT_WEBHOOK_SECRET": auditWebhookSecret}, "config: YUMDRAKE_AUDIT_WEBHOOK_URL:", ""},
		{"webhook url without a secret", map[string]string{"YUMDRAKE_AUDIT_WEBHOOK_URL": auditWebhookURL}, "config: YUMDRAKE_AUDIT_WEBHOOK_SECRET:", ""},
		{"webhook secret shorter than 32 characters", map[string]string{"YUMDRAKE_AUDIT_WEBHOOK_URL": auditWebhookURL, "YUMDRAKE_AUDIT_WEBHOOK_SECRET": "short-secret-do-not-print"}, "config: YUMDRAKE_AUDIT_WEBHOOK_SECRET:", "short-secret-do-not-print"},
		{"webhook secret still the placeholder", map[string]string{"YUMDRAKE_AUDIT_WEBHOOK_URL": auditWebhookURL, "YUMDRAKE_AUDIT_WEBHOOK_SECRET": "<placeholder-audit-secret-0123456789>"}, "config: YUMDRAKE_AUDIT_WEBHOOK_SECRET:", "<placeholder-audit-secret-0123456789>"},
		{"webhook secret without a url", map[string]string{"YUMDRAKE_AUDIT_WEBHOOK_SECRET": auditWebhookSecret}, "config: YUMDRAKE_AUDIT_WEBHOOK_SECRET: needs YUMDRAKE_AUDIT_WEBHOOK_URL", ""},
		{"interval below one second", map[string]string{"YUMDRAKE_AUDIT_STREAM_INTERVAL": "500ms"}, "config: YUMDRAKE_AUDIT_STREAM_INTERVAL:", ""},
		{"interval above five minutes", map[string]string{"YUMDRAKE_AUDIT_STREAM_INTERVAL": "10m"}, "config: YUMDRAKE_AUDIT_STREAM_INTERVAL:", ""},
		{"interval not a duration", map[string]string{"YUMDRAKE_AUDIT_STREAM_INTERVAL": "often"}, "config: YUMDRAKE_AUDIT_STREAM_INTERVAL:", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := LoadOrchestrator(auditEnv(tc.env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadOrchestrator() error = %v, want one containing %q", err, tc.want)
			}
			if tc.leak != "" && strings.Contains(err.Error(), tc.leak) {
				t.Errorf("error %q echoes the value", err)
			}
		})
	}
}

func TestAuditWebhookSecretIsNotPrinted(t *testing.T) {
	cfg, err := LoadOrchestrator(auditEnv(map[string]string{
		"YUMDRAKE_AUDIT_WEBHOOK_URL":    auditWebhookURL,
		"YUMDRAKE_AUDIT_WEBHOOK_SECRET": auditWebhookSecret,
	}))
	if err != nil {
		t.Fatalf("LoadOrchestrator() error = %v", err)
	}
	printed := fmt.Sprintf("%v %+v %#v", cfg.AuditStream, cfg.AuditStream, cfg.AuditStream)
	if strings.Contains(printed, auditWebhookSecret) {
		t.Errorf("formatted AuditStream prints the webhook secret: %s", printed)
	}
}
