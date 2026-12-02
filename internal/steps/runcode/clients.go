package runcode

import (
	"context"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// ECSAPI is the part of the ECS client the executor uses; *ecs.Client
// satisfies it.
type ECSAPI interface {
	DescribeTaskDefinition(ctx context.Context, in *ecs.DescribeTaskDefinitionInput, opts ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error)
	RegisterTaskDefinition(ctx context.Context, in *ecs.RegisterTaskDefinitionInput, opts ...func(*ecs.Options)) (*ecs.RegisterTaskDefinitionOutput, error)
	RunTask(ctx context.Context, in *ecs.RunTaskInput, opts ...func(*ecs.Options)) (*ecs.RunTaskOutput, error)
	DescribeTasks(ctx context.Context, in *ecs.DescribeTasksInput, opts ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
	ListTasks(ctx context.Context, in *ecs.ListTasksInput, opts ...func(*ecs.Options)) (*ecs.ListTasksOutput, error)
	StopTask(ctx context.Context, in *ecs.StopTaskInput, opts ...func(*ecs.Options)) (*ecs.StopTaskOutput, error)
}

// LogsAPI is the part of the CloudWatch Logs client the executor uses.
type LogsAPI interface {
	GetLogEvents(ctx context.Context, in *cloudwatchlogs.GetLogEventsInput, opts ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.GetLogEventsOutput, error)
}

// SecretsAPI is the part of the Secrets Manager client the runner uses to read
// a value it must mask; *secretsmanager.Client satisfies it. The region of each
// call is set per call, from the secret's ARN.
type SecretsAPI interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// Store is the runner's own identity's S3 client: what the workspace needs,
// plus the server-side copy the cache uses. *s3.Client satisfies it.
type Store interface {
	workspace.S3
	CopyObject(ctx context.Context, in *s3.CopyObjectInput, opts ...func(*s3.Options)) (*s3.CopyObjectOutput, error)
}

// Presigner makes the links the task uses to reach the workspace, signed with
// the runner's own credentials.
type Presigner interface {
	Get(ctx context.Context, bucket, key string, lifetime time.Duration) (string, error)
	Put(ctx context.Context, bucket, key string, lifetime time.Duration) (string, error)
	// GetAt is a download link for the object at the given identity and no other:
	// signed for its version when it has one, else for its ETag, which the
	// client must send as If-Match (in Link.Headers).
	GetAt(ctx context.Context, bucket, key string, at workspace.At, lifetime time.Duration) (Link, error)
	// CredentialLife is how long the signing credentials stay valid; limited is
	// false when they do not expire or the runner cannot tell. A link stops
	// working when the credentials that signed it expire.
	CredentialLife(ctx context.Context) (remaining time.Duration, limited bool, err error)
}

// Link is a presigned address and the headers the client must send with it for
// the signature to hold.
type Link struct {
	URL     string
	Headers map[string]string
}

// CredentialRefresher is implemented by a Presigner whose credentials are
// cached: RefreshCredentials drops the cached ones so that the next
// CredentialLife asks the provider again.
type CredentialRefresher interface {
	RefreshCredentials(ctx context.Context)
}

// sdkPresigner signs with the SDK. endpoint, when set, is the S3 address the
// links point at (an emulator whose address differs between the runner and a
// container).
type sdkPresigner struct {
	presign     *s3.PresignClient
	credentials aws.CredentialsProvider
}

// NewPresigner returns the SDK presigner over cfg. endpoint may be empty.
func NewPresigner(cfg aws.Config, options awsx.Options, endpoint string) Presigner {
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = options.UsePathStyleS3()
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
		}
		// A link has no body to checksum: the default would sign a checksum
		// header the task's curl does not send.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	})
	return &sdkPresigner{presign: s3.NewPresignClient(client), credentials: cfg.Credentials}
}

func (p *sdkPresigner) Get(ctx context.Context, bucket, key string, lifetime time.Duration) (string, error) {
	out, err := p.presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)},
		func(o *s3.PresignOptions) { o.Expires = lifetime })
	if err != nil {
		return "", err
	}
	return out.URL, nil
}

func (p *sdkPresigner) GetAt(ctx context.Context, bucket, key string, at workspace.At, lifetime time.Duration) (Link, error) {
	in := &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}
	link := Link{}
	if at.VersionID != "" {
		in.VersionId = aws.String(at.VersionID)
	} else {
		in.IfMatch = aws.String(at.ETag)
		link.Headers = map[string]string{"If-Match": at.ETag}
	}
	out, err := p.presign.PresignGetObject(ctx, in, func(o *s3.PresignOptions) { o.Expires = lifetime })
	if err != nil {
		return Link{}, err
	}
	link.URL = out.URL
	return link, nil
}

func (p *sdkPresigner) Put(ctx context.Context, bucket, key string, lifetime time.Duration) (string, error) {
	out, err := p.presign.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)},
		func(o *s3.PresignOptions) { o.Expires = lifetime })
	if err != nil {
		return "", err
	}
	return out.URL, nil
}

// RefreshCredentials invalidates the SDK's credentials cache, when there is one.
func (p *sdkPresigner) RefreshCredentials(context.Context) {
	if cache, ok := p.credentials.(*aws.CredentialsCache); ok {
		cache.Invalidate()
	}
}

func (p *sdkPresigner) CredentialLife(ctx context.Context) (time.Duration, bool, error) {
	if p.credentials == nil {
		return 0, false, nil
	}
	creds, err := p.credentials.Retrieve(ctx)
	if err != nil {
		return 0, false, err
	}
	if !creds.CanExpire {
		return 0, false, nil
	}
	return time.Until(creds.Expires), true, nil
}

// NewECS and NewLogs build the SDK clients over cfg; the endpoint override of
// an emulator is already part of cfg (awsx.BaseConfig).
func NewECS(cfg aws.Config) ECSAPI { return ecs.NewFromConfig(cfg) }

// NewLogs builds the CloudWatch Logs client.
func NewLogs(cfg aws.Config) LogsAPI { return cloudwatchlogs.NewFromConfig(cfg) }

// NewSecrets builds the Secrets Manager client of the runner's own identity.
func NewSecrets(cfg aws.Config) SecretsAPI { return secretsmanager.NewFromConfig(cfg) }

// NewStore builds the S3 client of the runner's own identity.
func NewStore(cfg aws.Config, options awsx.Options) Store {
	return s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = options.UsePathStyleS3() })
}
