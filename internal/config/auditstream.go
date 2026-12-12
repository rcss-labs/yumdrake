package config

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultAuditS3Prefix       = "audit/"
	defaultAuditLockMode       = "COMPLIANCE"
	defaultAuditLogStream      = "yumdrake-audit"
	maxAuditS3PrefixBytes      = 512
	maxAuditRetentionDays      = 36500
	minAuditWebhookSecretChars = 32
	minAuditInterval           = time.Second
	maxAuditInterval           = 5 * time.Minute
)

var (
	auditLogGroupPattern  = regexp.MustCompile(`^[.\-_/#A-Za-z0-9]{1,512}$`)
	auditLogStreamPattern = regexp.MustCompile(`^[^:*]{1,512}$`)
)

// AuditStream configures where audit events are sent besides the database
// (YUMDRAKE_AUDIT_*). Every target is off unless its variables are set; the
// hash chain is kept either way.
type AuditStream struct {
	// S3Bucket (YUMDRAKE_AUDIT_S3_BUCKET) is a bucket with Object Lock
	// enabled; S3Prefix (YUMDRAKE_AUDIT_S3_PREFIX, default "audit/", "" or
	// ending in "/") goes in front of the object keys. S3Retention
	// (YUMDRAKE_AUDIT_S3_RETENTION_DAYS, 0..36500, default 0 = the bucket's
	// default retention) and S3LockMode (YUMDRAKE_AUDIT_S3_LOCK_MODE,
	// COMPLIANCE or GOVERNANCE, default COMPLIANCE) set Object Lock per object.
	S3Bucket    string
	S3Prefix    string
	S3Retention time.Duration
	S3LockMode  string
	// CloudWatchLogGroup (YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP) must exist;
	// CloudWatchLogStream (YUMDRAKE_AUDIT_CLOUDWATCH_LOG_STREAM, default
	// yumdrake-audit) is created when missing.
	CloudWatchLogGroup  string
	CloudWatchLogStream string
	// WebhookURL (YUMDRAKE_AUDIT_WEBHOOK_URL) receives signed batches;
	// WebhookSecret (YUMDRAKE_AUDIT_WEBHOOK_SECRET, at least 32 characters,
	// required with the URL) keys the HMAC.
	WebhookURL    string
	WebhookSecret Secret
	// Interval (YUMDRAKE_AUDIT_STREAM_INTERVAL, default 5s) is how often events
	// are sealed and due deliveries are sent.
	Interval time.Duration
}

// auditStream reads the YUMDRAKE_AUDIT_* variables. Settings that only make
// sense with a target are refused when that target is off, so a forgotten
// variable cannot silently do nothing. Messages never echo a value.
func (l *loader) auditStream() AuditStream {
	var a AuditStream
	a.Interval = l.duration("YUMDRAKE_AUDIT_STREAM_INTERVAL", "5s")
	if a.Interval != 0 && (a.Interval < minAuditInterval || a.Interval > maxAuditInterval) {
		l.fail("YUMDRAKE_AUDIT_STREAM_INTERVAL", "must be between 1s and 5m")
	}

	l.auditS3(&a)
	l.auditCloudWatch(&a)
	l.auditWebhook(&a)
	return a
}

func (l *loader) auditS3(a *AuditStream) {
	const (
		bucketVar    = "YUMDRAKE_AUDIT_S3_BUCKET"
		prefixVar    = "YUMDRAKE_AUDIT_S3_PREFIX"
		retentionVar = "YUMDRAKE_AUDIT_S3_RETENTION_DAYS"
		lockModeVar  = "YUMDRAKE_AUDIT_S3_LOCK_MODE"
	)
	a.S3Bucket = l.getenv(bucketVar)
	if a.S3Bucket == "" {
		for _, variable := range []string{prefixVar, retentionVar, lockModeVar} {
			if l.getenv(variable) != "" {
				l.fail(variable, "needs "+bucketVar)
			}
		}
		return
	}
	if !bucketNamePattern.MatchString(a.S3Bucket) || strings.Contains(a.S3Bucket, "..") {
		l.fail(bucketVar, "must be a valid S3 bucket name (3 to 63 lowercase letters, digits, '-' or '.')")
	}

	a.S3Prefix = l.valueOr(prefixVar, defaultAuditS3Prefix)
	if len(a.S3Prefix) > maxAuditS3PrefixBytes || strings.HasPrefix(a.S3Prefix, "/") || !strings.HasSuffix(a.S3Prefix, "/") {
		l.fail(prefixVar, "must be at most 512 bytes, not start with '/', and end with '/'")
	}

	days := l.intInRange(retentionVar, "0", 0, maxAuditRetentionDays)
	a.S3Retention = time.Duration(days) * 24 * time.Hour

	a.S3LockMode = l.valueOr(lockModeVar, defaultAuditLockMode)
	switch a.S3LockMode {
	case "COMPLIANCE", "GOVERNANCE":
	default:
		l.fail(lockModeVar, "must be COMPLIANCE or GOVERNANCE")
	}
	if l.getenv(lockModeVar) != "" && days == 0 {
		l.fail(lockModeVar, "needs "+retentionVar)
	}
}

func (l *loader) auditCloudWatch(a *AuditStream) {
	const (
		groupVar  = "YUMDRAKE_AUDIT_CLOUDWATCH_LOG_GROUP"
		streamVar = "YUMDRAKE_AUDIT_CLOUDWATCH_LOG_STREAM"
	)
	a.CloudWatchLogGroup = l.getenv(groupVar)
	if a.CloudWatchLogGroup == "" {
		if l.getenv(streamVar) != "" {
			l.fail(streamVar, "needs "+groupVar)
		}
		return
	}
	if !auditLogGroupPattern.MatchString(a.CloudWatchLogGroup) {
		l.fail(groupVar, "must be 1 to 512 letters, digits, or any of . - _ / #")
	}

	a.CloudWatchLogStream = l.valueOr(streamVar, defaultAuditLogStream)
	if !auditLogStreamPattern.MatchString(a.CloudWatchLogStream) {
		l.fail(streamVar, "must be 1 to 512 characters, none of ':' or '*'")
	}
}

func (l *loader) auditWebhook(a *AuditStream) {
	const (
		urlVar    = "YUMDRAKE_AUDIT_WEBHOOK_URL"
		secretVar = "YUMDRAKE_AUDIT_WEBHOOK_SECRET" //nolint:gosec // variable name, not a credential
	)
	a.WebhookURL = l.getenv(urlVar)
	secret := l.getenv(secretVar)
	if a.WebhookURL == "" {
		if secret != "" {
			l.fail(secretVar, "needs "+urlVar)
		}
		return
	}
	if reason := validateHTTPURL(a.WebhookURL); reason != "" {
		l.fail(urlVar, reason)
	}
	if secret == "" {
		l.fail(secretVar, "is required with "+urlVar)
		return
	}
	l.refusePlaceholder(secretVar, secret)
	if utf8.RuneCountInString(secret) < minAuditWebhookSecretChars {
		l.fail(secretVar, "must be at least 32 characters")
	}
	a.WebhookSecret = Secret(secret)
}
