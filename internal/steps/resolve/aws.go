package resolve

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	aas "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling"
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/lambdametrics"
)

// ECSAPI is the part of the ECS client the resolve and revalidate steps use.
// *ecs.Client satisfies it.
type ECSAPI interface {
	DescribeServices(ctx context.Context, in *ecs.DescribeServicesInput, opts ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error)
	DescribeTaskDefinition(ctx context.Context, in *ecs.DescribeTaskDefinitionInput, opts ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error)
}

// ScalingAPI is the part of the Application Auto Scaling client the resolve step
// uses, to show what an ecs-shutdown would lower. *applicationautoscaling.Client
// satisfies it.
type ScalingAPI interface {
	DescribeScalableTargets(ctx context.Context, in *aas.DescribeScalableTargetsInput, opts ...func(*aas.Options)) (*aas.DescribeScalableTargetsOutput, error)
}

// ECRAPI is the part of the ECR client the steps use. *ecr.Client satisfies it.
type ECRAPI interface {
	DescribeImages(ctx context.Context, in *ecr.DescribeImagesInput, opts ...func(*ecr.Options)) (*ecr.DescribeImagesOutput, error)
}

// S3API is the part of the S3 client the steps use. *s3.Client satisfies it.
type S3API interface {
	GetObject(ctx context.Context, in *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error)
}

// S3PlanAPI is what the plan of an S3 step reads: one object's head, a prefix's
// listing and whether a bucket can be reached. The client behind Clients.S3
// implements it when the step needs it; *s3.Client does.
type S3PlanAPI interface {
	HeadObject(ctx context.Context, in *s3.HeadObjectInput, opts ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
	HeadBucket(ctx context.Context, in *s3.HeadBucketInput, opts ...func(*s3.Options)) (*s3.HeadBucketOutput, error)
}

// PlanS3 returns the client's S3 side as an S3PlanAPI.
func (c Clients) PlanS3() (S3PlanAPI, bool) {
	api, ok := c.S3.(S3PlanAPI)
	return api, ok
}

// CloudFrontAPI is the part of the CloudFront client the plans of a
// cf-invalidation, a cf-origin and a restore-cf-origin step use.
// *cloudfront.Client satisfies it.
type CloudFrontAPI interface {
	GetDistribution(ctx context.Context, in *cloudfront.GetDistributionInput, opts ...func(*cloudfront.Options)) (*cloudfront.GetDistributionOutput, error)
	GetDistributionConfig(ctx context.Context, in *cloudfront.GetDistributionConfigInput, opts ...func(*cloudfront.Options)) (*cloudfront.GetDistributionConfigOutput, error)
}

// Route53API is the part of the Route 53 client the plans of a route53-record
// and a restore-route53-record step use. *route53.Client satisfies it.
type Route53API interface {
	GetHostedZone(ctx context.Context, in *route53.GetHostedZoneInput, opts ...func(*route53.Options)) (*route53.GetHostedZoneOutput, error)
	ListResourceRecordSets(ctx context.Context, in *route53.ListResourceRecordSetsInput, opts ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error)
}

// EC2API is the part of the EC2 client the ec2-action plan and executor use.
// *ec2.Client satisfies it.
type EC2API interface {
	DescribeInstances(ctx context.Context, in *ec2.DescribeInstancesInput, opts ...func(*ec2.Options)) (*ec2.DescribeInstancesOutput, error)
	DescribeInstanceStatus(ctx context.Context, in *ec2.DescribeInstanceStatusInput, opts ...func(*ec2.Options)) (*ec2.DescribeInstanceStatusOutput, error)
	StartInstances(ctx context.Context, in *ec2.StartInstancesInput, opts ...func(*ec2.Options)) (*ec2.StartInstancesOutput, error)
	StopInstances(ctx context.Context, in *ec2.StopInstancesInput, opts ...func(*ec2.Options)) (*ec2.StopInstancesOutput, error)
	RebootInstances(ctx context.Context, in *ec2.RebootInstancesInput, opts ...func(*ec2.Options)) (*ec2.RebootInstancesOutput, error)
}

// AutoScalingAPI is the part of the EC2 Auto Scaling client the asg-action plan
// and executor use (and the ec2-action plan, to find instances that belong to a
// group). *autoscaling.Client satisfies it. It is not Application Auto Scaling
// (ScalingAPI), which scales ECS services.
type AutoScalingAPI interface {
	DescribeAutoScalingInstances(ctx context.Context, in *autoscaling.DescribeAutoScalingInstancesInput, opts ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingInstancesOutput, error)
	DescribeAutoScalingGroups(ctx context.Context, in *autoscaling.DescribeAutoScalingGroupsInput, opts ...func(*autoscaling.Options)) (*autoscaling.DescribeAutoScalingGroupsOutput, error)
	UpdateAutoScalingGroup(ctx context.Context, in *autoscaling.UpdateAutoScalingGroupInput, opts ...func(*autoscaling.Options)) (*autoscaling.UpdateAutoScalingGroupOutput, error)
	CreateOrUpdateTags(ctx context.Context, in *autoscaling.CreateOrUpdateTagsInput, opts ...func(*autoscaling.Options)) (*autoscaling.CreateOrUpdateTagsOutput, error)
	DeleteTags(ctx context.Context, in *autoscaling.DeleteTagsInput, opts ...func(*autoscaling.Options)) (*autoscaling.DeleteTagsOutput, error)
	StartInstanceRefresh(ctx context.Context, in *autoscaling.StartInstanceRefreshInput, opts ...func(*autoscaling.Options)) (*autoscaling.StartInstanceRefreshOutput, error)
	DescribeInstanceRefreshes(ctx context.Context, in *autoscaling.DescribeInstanceRefreshesInput, opts ...func(*autoscaling.Options)) (*autoscaling.DescribeInstanceRefreshesOutput, error)
}

// LambdaAPI is the part of the Lambda client the lambda-deploy, lambda-invoke
// and restore-lambda plans and executors use. *lambda.Client satisfies it.
type LambdaAPI interface {
	GetFunction(ctx context.Context, in *lambda.GetFunctionInput, opts ...func(*lambda.Options)) (*lambda.GetFunctionOutput, error)
	GetFunctionConfiguration(ctx context.Context, in *lambda.GetFunctionConfigurationInput, opts ...func(*lambda.Options)) (*lambda.GetFunctionConfigurationOutput, error)
	UpdateFunctionCode(ctx context.Context, in *lambda.UpdateFunctionCodeInput, opts ...func(*lambda.Options)) (*lambda.UpdateFunctionCodeOutput, error)
	PublishVersion(ctx context.Context, in *lambda.PublishVersionInput, opts ...func(*lambda.Options)) (*lambda.PublishVersionOutput, error)
	ListVersionsByFunction(ctx context.Context, in *lambda.ListVersionsByFunctionInput, opts ...func(*lambda.Options)) (*lambda.ListVersionsByFunctionOutput, error)
	GetAlias(ctx context.Context, in *lambda.GetAliasInput, opts ...func(*lambda.Options)) (*lambda.GetAliasOutput, error)
	UpdateAlias(ctx context.Context, in *lambda.UpdateAliasInput, opts ...func(*lambda.Options)) (*lambda.UpdateAliasOutput, error)
	Invoke(ctx context.Context, in *lambda.InvokeInput, opts ...func(*lambda.Options)) (*lambda.InvokeOutput, error)
}

// RDSAPI is the part of the RDS client the rds-action plan and executor use.
// *rds.Client satisfies it.
type RDSAPI interface {
	DescribeDBInstances(ctx context.Context, in *rds.DescribeDBInstancesInput, opts ...func(*rds.Options)) (*rds.DescribeDBInstancesOutput, error)
	DescribeDBClusters(ctx context.Context, in *rds.DescribeDBClustersInput, opts ...func(*rds.Options)) (*rds.DescribeDBClustersOutput, error)
	StopDBInstance(ctx context.Context, in *rds.StopDBInstanceInput, opts ...func(*rds.Options)) (*rds.StopDBInstanceOutput, error)
	StartDBInstance(ctx context.Context, in *rds.StartDBInstanceInput, opts ...func(*rds.Options)) (*rds.StartDBInstanceOutput, error)
	RebootDBInstance(ctx context.Context, in *rds.RebootDBInstanceInput, opts ...func(*rds.Options)) (*rds.RebootDBInstanceOutput, error)
	StopDBCluster(ctx context.Context, in *rds.StopDBClusterInput, opts ...func(*rds.Options)) (*rds.StopDBClusterOutput, error)
	StartDBCluster(ctx context.Context, in *rds.StartDBClusterInput, opts ...func(*rds.Options)) (*rds.StartDBClusterOutput, error)
	DescribeDBSnapshots(ctx context.Context, in *rds.DescribeDBSnapshotsInput, opts ...func(*rds.Options)) (*rds.DescribeDBSnapshotsOutput, error)
	DescribeDBClusterSnapshots(ctx context.Context, in *rds.DescribeDBClusterSnapshotsInput, opts ...func(*rds.Options)) (*rds.DescribeDBClusterSnapshotsOutput, error)
	CreateDBSnapshot(ctx context.Context, in *rds.CreateDBSnapshotInput, opts ...func(*rds.Options)) (*rds.CreateDBSnapshotOutput, error)
	CreateDBClusterSnapshot(ctx context.Context, in *rds.CreateDBClusterSnapshotInput, opts ...func(*rds.Options)) (*rds.CreateDBClusterSnapshotOutput, error)
}

// EventsAPI is the part of the EventBridge client the events-rule plan and
// executor use. *eventbridge.Client satisfies it.
type EventsAPI interface {
	ListRules(ctx context.Context, in *eventbridge.ListRulesInput, opts ...func(*eventbridge.Options)) (*eventbridge.ListRulesOutput, error)
	ListTagsForResource(ctx context.Context, in *eventbridge.ListTagsForResourceInput, opts ...func(*eventbridge.Options)) (*eventbridge.ListTagsForResourceOutput, error)
	DescribeRule(ctx context.Context, in *eventbridge.DescribeRuleInput, opts ...func(*eventbridge.Options)) (*eventbridge.DescribeRuleOutput, error)
	DisableRule(ctx context.Context, in *eventbridge.DisableRuleInput, opts ...func(*eventbridge.Options)) (*eventbridge.DisableRuleOutput, error)
	EnableRule(ctx context.Context, in *eventbridge.EnableRuleInput, opts ...func(*eventbridge.Options)) (*eventbridge.EnableRuleOutput, error)
	TagResource(ctx context.Context, in *eventbridge.TagResourceInput, opts ...func(*eventbridge.Options)) (*eventbridge.TagResourceOutput, error)
	UntagResource(ctx context.Context, in *eventbridge.UntagResourceInput, opts ...func(*eventbridge.Options)) (*eventbridge.UntagResourceOutput, error)
}

// SSMAPI is the part of the Systems Manager client the ssm-command plan and
// executor use. *ssm.Client satisfies it.
type SSMAPI interface {
	DescribeInstanceInformation(ctx context.Context, in *ssm.DescribeInstanceInformationInput, opts ...func(*ssm.Options)) (*ssm.DescribeInstanceInformationOutput, error)
	SendCommand(ctx context.Context, in *ssm.SendCommandInput, opts ...func(*ssm.Options)) (*ssm.SendCommandOutput, error)
	ListCommands(ctx context.Context, in *ssm.ListCommandsInput, opts ...func(*ssm.Options)) (*ssm.ListCommandsOutput, error)
	ListCommandInvocations(ctx context.Context, in *ssm.ListCommandInvocationsInput, opts ...func(*ssm.Options)) (*ssm.ListCommandInvocationsOutput, error)
	GetCommandInvocation(ctx context.Context, in *ssm.GetCommandInvocationInput, opts ...func(*ssm.Options)) (*ssm.GetCommandInvocationOutput, error)
	CancelCommand(ctx context.Context, in *ssm.CancelCommandInput, opts ...func(*ssm.Options)) (*ssm.CancelCommandOutput, error)
}

// EKSAPI is the part of the EKS client the eks-nodegroup and eks-addon plans
// and executors use. *eks.Client satisfies it.
type EKSAPI interface {
	DescribeCluster(ctx context.Context, in *eks.DescribeClusterInput, opts ...func(*eks.Options)) (*eks.DescribeClusterOutput, error)
	DescribeNodegroup(ctx context.Context, in *eks.DescribeNodegroupInput, opts ...func(*eks.Options)) (*eks.DescribeNodegroupOutput, error)
	UpdateNodegroupVersion(ctx context.Context, in *eks.UpdateNodegroupVersionInput, opts ...func(*eks.Options)) (*eks.UpdateNodegroupVersionOutput, error)
	UpdateNodegroupConfig(ctx context.Context, in *eks.UpdateNodegroupConfigInput, opts ...func(*eks.Options)) (*eks.UpdateNodegroupConfigOutput, error)
	DescribeAddon(ctx context.Context, in *eks.DescribeAddonInput, opts ...func(*eks.Options)) (*eks.DescribeAddonOutput, error)
	DescribeAddonVersions(ctx context.Context, in *eks.DescribeAddonVersionsInput, opts ...func(*eks.Options)) (*eks.DescribeAddonVersionsOutput, error)
	UpdateAddon(ctx context.Context, in *eks.UpdateAddonInput, opts ...func(*eks.Options)) (*eks.UpdateAddonOutput, error)
	ListUpdates(ctx context.Context, in *eks.ListUpdatesInput, opts ...func(*eks.Options)) (*eks.ListUpdatesOutput, error)
	DescribeUpdate(ctx context.Context, in *eks.DescribeUpdateInput, opts ...func(*eks.Options)) (*eks.DescribeUpdateOutput, error)
}

// STSAPI is the part of the STS client the steps use: asking which account a
// credential signs in to. *sts.Client satisfies it.
type STSAPI interface {
	GetCallerIdentity(ctx context.Context, in *sts.GetCallerIdentityInput, opts ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error)
}

// Clients are the AWS clients for one account and region.
type Clients struct {
	ECS ECSAPI
	ECR ECRAPI
	S3  S3API
	STS STSAPI
	// Scaling is only used for services an ecs-shutdown or ecs-resume step covers.
	Scaling ScalingAPI
	// CloudFront is only used for the distribution of a cf-invalidation, cf-origin or restore-cf-origin step.
	CloudFront CloudFrontAPI
	// Route53 is only used for the zone of a route53-record or restore-route53-record step.
	Route53 Route53API
	// EC2 and AutoScaling are only used for ec2-action and asg-action steps.
	EC2         EC2API
	AutoScaling AutoScalingAPI
	// Lambda is only used for lambda-deploy, lambda-invoke and restore-lambda steps.
	Lambda LambdaAPI
	// Events is only used for events-rule steps.
	Events EventsAPI
	// RDS is only used for rds-action steps.
	RDS RDSAPI
	// SSM is only used for ssm-command steps.
	SSM SSMAPI
	// EKS is only used for eks-nodegroup and eks-addon steps.
	EKS EKSAPI
	// CloudWatch is only used for lambda-check and lambda-shift steps (the alarms they name).
	CloudWatch lambdametrics.CloudWatchAPI
}

// NewClients builds the SDK clients over cfg. S3 uses path-style addressing
// when o points the SDK at an emulator. Throttling is retried by the retryer
// awsx configures (10 attempts, jittered backoff); nothing here adds to it.
func NewClients(cfg aws.Config, o awsx.Options) Clients {
	return Clients{
		ECS: ecs.NewFromConfig(cfg),
		ECR: ecr.NewFromConfig(cfg),
		S3:  s3.NewFromConfig(cfg, func(so *s3.Options) { so.UsePathStyle = o.UsePathStyleS3() }),
		STS: sts.NewFromConfig(cfg),

		Scaling: aas.NewFromConfig(cfg),

		CloudFront: cloudfront.NewFromConfig(cfg),
		Route53:    route53.NewFromConfig(cfg),

		EC2:         ec2.NewFromConfig(cfg),
		AutoScaling: autoscaling.NewFromConfig(cfg),
		Lambda:      lambda.NewFromConfig(cfg),
		Events:      eventbridge.NewFromConfig(cfg),
		RDS:         rds.NewFromConfig(cfg),
		SSM:         ssm.NewFromConfig(cfg),
		EKS:         eks.NewFromConfig(cfg),
		CloudWatch:  cloudwatch.NewFromConfig(cfg),
	}
}

// CallTimeout bounds one AWS call, so a stalled connection cannot hold a leg
// until TCP gives up. The call includes the SDK's retries (up to 10 attempts,
// waiting up to 20s between them, see awsx), so it must leave room for a
// throttled call to be waited out: a 30s bound cut those retries off after the
// first few. It is a variable only so tests can shorten it.
var CallTimeout = 3 * time.Minute

// AccountMismatchError says a credential signs in to another account than the
// environment's. Both ids are public, so the text is safe to show.
type AccountMismatchError struct{ Got, Want string }

func (e *AccountMismatchError) Error() string {
	return fmt.Sprintf("the deployment credential signs in to account %s, not the environment's account %s", e.Got, e.Want)
}

// CheckCallerAccount fails with an *AccountMismatchError unless the credential
// behind clients signs in to wantAccount.
func CheckCallerAccount(ctx context.Context, clients Clients, wantAccount string) error {
	if clients.STS == nil {
		return errors.New("no STS client to check the credential's account")
	}
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	identity, err := clients.STS.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return err
	}
	if got := aws.ToString(identity.Account); got != wantAccount {
		return &AccountMismatchError{Got: got, Want: wantAccount}
	}
	return nil
}

// ARNScopeProblem is "" when arn belongs to account and, if region is not
// empty, to that region; otherwise it says which accounts or regions differ.
// An ARN with no account (an unusable answer) is a problem too: a service is
// never accepted by name alone.
func ARNScopeProblem(arn, account, region string) string {
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) < 6 || parts[0] != "arn" {
		return "its ARN is missing or unusable, so its account cannot be checked"
	}
	if parts[4] != account {
		return fmt.Sprintf("it is in account %s, not the environment's account %s", parts[4], account)
	}
	if region != "" && parts[3] != region {
		return fmt.Sprintf("it is in region %s, not %s", parts[3], region)
	}
	return ""
}

// transientAWSError reports whether an AWS call may succeed if repeated:
// throttling, a server error or a timeout.
func transientAWSError(err error) bool {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch code := api.ErrorCode(); {
		case strings.HasPrefix(code, "Throttl"), code == "RequestLimitExceeded", code == "TooManyRequestsException",
			code == "ServiceUnavailable", code == "InternalError", code == "InternalFailure", code == "RequestTimeout", code == "SlowDown":
			return true
		}
	}
	var response *awshttp.ResponseError
	if errors.As(err, &response) && response.HTTPStatusCode() >= 500 {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}

// Retry runs fn up to attempts times, each under CallTimeout, waiting base,
// 2*base, 4*base... between tries, but only while the error is transient and
// ctx (the leg's) is still alive. It returns the last error.
func Retry(ctx context.Context, attempts int, base time.Duration, fn func(ctx context.Context) error) error {
	var err error
	for attempt := 0; attempt < max(attempts, 1); attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(base << (attempt - 1)):
			}
		}
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		err = fn(callCtx)
		cancel()
		if err == nil || ctx.Err() != nil || !transientAWSError(err) {
			return err
		}
	}
	return err
}

// ErrorDetail describes a failed AWS call for a check and a log line: the
// operation, the AWS error code and the request id, never the error message
// (which can quote ARNs, principals or content). Errors that are not AWS
// API errors get the code "RequestFailed", or "Canceled" and "Timeout" for
// the context errors.
func ErrorDetail(operation string, err error) string {
	code := "RequestFailed"
	var api smithy.APIError
	var mismatch *AccountMismatchError
	var local *fs.PathError
	switch {
	case errors.As(err, &mismatch):
		return fmt.Sprintf("%s failed: %s", operation, mismatch.Error())
	case errors.As(err, &api):
		code = api.ErrorCode()
	case errors.Is(err, context.Canceled):
		code = "Canceled"
	case errors.Is(err, context.DeadlineExceeded):
		code = "Timeout"
	case errors.As(err, &local):
		// A file on the runner itself: the system's words ("permission denied"), never the path.
		code = local.Err.Error()
	}
	var response *awshttp.ResponseError
	if errors.As(err, &response) && response.ServiceRequestID() != "" {
		return fmt.Sprintf("%s failed: %s (request id %s)", operation, code, response.ServiceRequestID())
	}
	return fmt.Sprintf("%s failed: %s", operation, code)
}

// ErrorCode returns the AWS error code of err, as ErrorDetail names it.
func ErrorCode(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}
