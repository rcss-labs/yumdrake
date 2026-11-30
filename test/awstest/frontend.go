package awstest

// Helpers for the resources a frontend deployment needs: a CloudFront
// distribution, an ECS cluster and a log group for run-code. Like the rest of
// the seeding they find what exists and create only what is missing, so the
// demo can seed again on a Floci that already holds them.

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
)

func (a *Account) cloudFront() *cloudfront.Client {
	return cloudfront.NewFromConfig(a.AWSConfig(Region), func(o *cloudfront.Options) { o.BaseEndpoint = aws.String(a.w.Endpoint) })
}

// EnsureDistribution returns the id of the distribution whose comment is
// comment, creating a minimal one (an S3 origin) when there is none. The id is
// chosen by the emulator, so callers find it again by the comment.
func (a *Account) EnsureDistribution(comment string) (id string) {
	a.w.t.Helper()
	ctx := context.Background()
	client := a.cloudFront()
	input := &cloudfront.ListDistributionsInput{}
	for {
		page, err := client.ListDistributions(ctx, input)
		if err != nil {
			a.w.t.Fatalf("awstest: ListDistributions: %v", err)
		}
		list := page.DistributionList
		if list == nil {
			break
		}
		for _, item := range list.Items {
			if aws.ToString(item.Comment) == comment {
				return aws.ToString(item.Id)
			}
		}
		if !aws.ToBool(list.IsTruncated) || list.NextMarker == nil {
			break
		}
		input.Marker = list.NextMarker
	}
	out, err := client.CreateDistribution(ctx, &cloudfront.CreateDistributionInput{DistributionConfig: &cftypes.DistributionConfig{
		CallerReference: aws.String(comment + "-" + RandomSuffix()), Comment: aws.String(comment), Enabled: aws.Bool(true),
		Origins: &cftypes.Origins{Quantity: aws.Int32(1), Items: []cftypes.Origin{{
			Id: aws.String("s3"), DomainName: aws.String("example-bucket.s3.amazonaws.com"),
			S3OriginConfig: &cftypes.S3OriginConfig{OriginAccessIdentity: aws.String("")},
		}}},
		DefaultCacheBehavior: &cftypes.DefaultCacheBehavior{
			TargetOriginId: aws.String("s3"), ViewerProtocolPolicy: cftypes.ViewerProtocolPolicyAllowAll,
			ForwardedValues: &cftypes.ForwardedValues{QueryString: aws.Bool(false), Cookies: &cftypes.CookiePreference{Forward: cftypes.ItemSelectionNone}},
			MinTTL:          aws.Int64(0),
		},
	}})
	if err != nil || out.Distribution == nil {
		a.w.t.Fatalf("awstest: CreateDistribution %s: %v", comment, err)
	}
	return aws.ToString(out.Distribution.Id)
}

// EnsureCluster creates an ECS cluster unless it exists (CreateCluster is idempotent).
func (a *Account) EnsureCluster(region, name string) {
	a.w.t.Helper()
	if _, err := ecs.NewFromConfig(a.AWSConfig(region)).CreateCluster(context.Background(), &ecs.CreateClusterInput{ClusterName: aws.String(name)}); err != nil {
		a.w.t.Fatalf("awstest: CreateCluster %s: %v", name, err)
	}
}

// EnsureLogGroup creates a CloudWatch Logs group unless it exists.
func (a *Account) EnsureLogGroup(region, name string) {
	a.w.t.Helper()
	_, err := cloudwatchlogs.NewFromConfig(a.AWSConfig(region)).CreateLogGroup(context.Background(), &cloudwatchlogs.CreateLogGroupInput{LogGroupName: aws.String(name)})
	var exists *types.ResourceAlreadyExistsException
	if err != nil && !errors.As(err, &exists) {
		a.w.t.Fatalf("awstest: CreateLogGroup %s: %v", name, err)
	}
}
