package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auditstream"
	"github.com/rcss-labs/yumdrake/internal/config"
)

// auditStreamService builds the audit stream: every configured target, in the
// order S3, CloudWatch Logs, webhook, and the sealer that chains waiting events
// into the hash chain. The chain is kept even with no target. Only the target
// names are logged, never a URL or a secret.
func auditStreamService(cfg config.Orchestrator, awsConfig aws.Config, pool *pgxpool.Pool, log *slog.Logger) *auditstream.Service {
	stream := cfg.AuditStream
	var targets []auditstream.Target
	if stream.S3Bucket != "" {
		client := s3.NewFromConfig(awsConfig, func(o *s3.Options) { o.UsePathStyle = cfg.AWS.UsePathStyleS3() })
		targets = append(targets, auditstream.NewS3Target(client, auditstream.S3Options{
			Bucket:    stream.S3Bucket,
			Prefix:    stream.S3Prefix,
			Retention: stream.S3Retention,
			LockMode:  stream.S3LockMode,
		}, time.Now))
	}
	if stream.CloudWatchLogGroup != "" {
		client := cloudwatchlogs.NewFromConfig(awsConfig)
		targets = append(targets, auditstream.NewCloudWatchTarget(client, stream.CloudWatchLogGroup, stream.CloudWatchLogStream, time.Now))
	}
	if stream.WebhookURL != "" {
		targets = append(targets, auditstream.NewWebhookTarget(nil, stream.WebhookURL, []byte(stream.WebhookSecret.Reveal())))
	}

	names := make([]string, 0, len(targets))
	for _, target := range targets {
		names = append(names, target.Name())
	}
	log.Info("audit stream", "targets", names)
	sealer := func(ctx context.Context, now time.Time) (int, error) {
		return audit.Seal(ctx, pool, names, now, audit.SealBatch)
	}
	return auditstream.NewService(auditstream.StoreOutbox(pool), sealer, targets, time.Now, log)
}
