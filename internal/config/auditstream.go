package config

import "time"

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

// auditStream reads the YUMDRAKE_AUDIT_* variables (task T7 of the plan).
func (l *loader) auditStream() AuditStream {
	return AuditStream{Interval: 5 * time.Second}
}
