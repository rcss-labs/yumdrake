package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/applicationautoscaling"
	aastypes "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	ebtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	smtypes "github.com/aws/aws-sdk-go-v2/service/secretsmanager/types"

	"github.com/rcss-labs/yumdrake/test/awstest"
)

// The feature-test resources: what the jobs under platform/jobs/features need in the demo's local AWS, all in the
// dev environment (account 111111111111). They are seeded next to the demo's own and found again by name, so a
// second seeding changes nothing. platform/services/batch.yaml and toolbox.yaml name them.
const (
	featureAccount = "111111111111"
	featureRegion  = awstest.Region

	// batchVersions are the versions of the service "batch" (folders of the build bucket, see batch.yaml).
	// 1.4.1 runs, 1.4.2 is in the repository, 1.5.0 exists only in the promote source (a promote copies it),
	// 1.6.0 exists in both with different images (a promote is refused) and 1.7.0 is an image that crashes.
	batchRunning   = "1.4.1"
	batchAlready   = "1.4.2"
	batchPromoted  = "1.5.0"
	batchConflict  = "1.6.0"
	batchCrashing  = "1.7.0"
	batchCluster   = "yd-c-batch-demo-dev"
	batchRepo      = "yd-batch-demo-dev"
	promoteSource  = "yd-promote-src-demo"
	logGroupBatch  = "/yd/demo/batch-dev"
	lambdaFunction = "yd-fn-demo-dev"
	lambdaAlias    = "live"
	lambdaRole     = "yd-fn-demo-role"
	buildBucket    = "yd-build-demo"
	// HookSecretName and HookSecretValue are the signing key of the demo's webhooks: public, like every demo value.
	hookSecretName  = "yumdrake-jobs/demo/hook-key"           //nolint:gosec // a secret name, not a credential
	hookSecretValue = "demo-hook-key-not-a-secret-0123456789" //nolint:gosec // the demo's public value
	// TriggerSecretName signs the webhook trigger's requests.
	triggerSecretName  = "yumdrake-jobs/demo/trigger-key"           //nolint:gosec // a secret name, not a credential
	triggerSecretValue = "demo-trigger-key-not-a-secret-0123456789" //nolint:gosec // the demo's public value
	// JobTokenSecretName is read by a run-code step that then tries to write it to an output.
	jobTokenSecretName  = "yumdrake-jobs/demo/job-token"           //nolint:gosec // a secret name, not a credential
	jobTokenSecretValue = "demo-job-token-not-a-secret-0123456789" //nolint:gosec // the demo's public value
	platformAccount     = "333333333333"
)

var batchAllVersions = []string{batchRunning, batchAlready, batchPromoted, batchConflict, batchCrashing}

// featureStack is what the feature jobs' platform files need to name that the emulator chose.
type featureStack struct {
	// EdgeDistributionID is the distribution with two origins (blue, green) the cf-origin jobs switch.
	EdgeDistributionID string
}

// edgeStandIn is the id the toolbox service file writes until the emulator's real one is known.
const edgeStandIn = "EDEMODEVEDGE"

func lambdaZip(version string) []byte {
	code := fmt.Sprintf(`def handler(event, context):
    if isinstance(event, dict) and event.get("fail"):
        raise Exception("asked to fail")
    print("running %s with", event)
    return {"code": %q, "event": event}
`, version, version)
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	entry, err := archive.Create("lambda_function.py")
	if err != nil {
		panic(err)
	}
	_, _ = entry.Write([]byte(code))
	if err := archive.Close(); err != nil {
		panic(err)
	}
	return buffer.Bytes()
}

// seedFeatures seeds the feature resources. It is idempotent.
func seedFeatures(w *awstest.World) *featureStack {
	ctx := context.Background()
	dev := w.Account(featureAccount)
	platform := w.Account(platformAccount)
	fail := func(what string, err error) {
		panic(fmt.Sprintf("seed feature resources: %s: %v", what, err))
	}

	// The ECS service "batch": a task of the demo image, with an auto scaling target, a log group, and the S3 folders
	// that list its versions.
	builds := w.Account(featureAccount)
	builds.EnsureBucket(buildBucket, false)
	for _, version := range batchAllVersions {
		builds.EnsureObject(buildBucket, "batch/"+version+"/image.txt", []byte("batch "+version+"\n"))
	}
	dev.EnsureRepoTags(featureRegion, batchRepo, batchRunning, batchAlready)
	dev.EnsureCrashingTag(featureRegion, batchRepo, batchCrashing, awstest.CrashExitCode)
	if _, ok := dev.RepoTags(featureRegion, batchRepo)[batchConflict]; !ok {
		dev.RepoImage(featureRegion, batchRepo, batchConflict, "other")
	}
	repoURI := fmt.Sprintf("%s.dkr.ecr.%s.amazonaws.com/%s", featureAccount, featureRegion, batchRepo)
	dev.EnsureService(featureRegion, batchCluster, "batch", repoURI+":"+batchRunning)
	// The source of ecr-promote: a repository with the version that is only there and the one that conflicts.
	dev.EnsureRepoTags(featureRegion, promoteSource, batchAlready, batchPromoted, batchConflict)
	dev.EnsureLogGroup(featureRegion, logGroupBatch)

	scaling := applicationautoscaling.NewFromConfig(dev.AWSConfig(featureRegion))
	if _, err := scaling.RegisterScalableTarget(ctx, &applicationautoscaling.RegisterScalableTargetInput{
		ServiceNamespace: aastypes.ServiceNamespaceEcs, ScalableDimension: aastypes.ScalableDimensionECSServiceDesiredCount,
		ResourceId: aws.String("service/" + batchCluster + "/batch"), MinCapacity: aws.Int32(1), MaxCapacity: aws.Int32(4),
	}); err != nil {
		fail("RegisterScalableTarget", err)
	}

	// The Lambda function of "toolbox": the first package, a published version and the alias the deploys move.
	// Its second package sits in S3 for lambda-deploy; a third is not a zip, so the deploy of it is refused by Lambda.
	builds.EnsureObject(buildBucket, "toolbox/fn-v1.zip", lambdaZip("v1"))
	builds.EnsureObject(buildBucket, "toolbox/fn-v2.zip", lambdaZip("v2"))
	builds.EnsureObject(buildBucket, "toolbox/fn-broken.zip", []byte("this is not a zip file"))
	lam := lambda.NewFromConfig(dev.AWSConfig(featureRegion))
	if _, err := lam.GetFunction(ctx, &lambda.GetFunctionInput{FunctionName: aws.String(lambdaFunction)}); err != nil {
		var missing *lambdatypes.ResourceNotFoundException
		if !errors.As(err, &missing) {
			fail("GetFunction", err)
		}
		role := dev.Role(lambdaRole)
		if _, err := lam.CreateFunction(ctx, &lambda.CreateFunctionInput{
			FunctionName: aws.String(lambdaFunction), Runtime: lambdatypes.RuntimePython312, Handler: aws.String("lambda_function.handler"),
			Role: aws.String(role), Code: &lambdatypes.FunctionCode{ZipFile: lambdaZip("v1")}, Publish: true,
		}); err != nil {
			fail("CreateFunction", err)
		}
		if _, err := lam.CreateAlias(ctx, &lambda.CreateAliasInput{
			FunctionName: aws.String(lambdaFunction), Name: aws.String(lambdaAlias), FunctionVersion: aws.String("1"),
		}); err != nil {
			fail("CreateAlias", err)
		}
	}

	// Two rules the events-rule steps switch, found by their tag.
	events := eventbridge.NewFromConfig(dev.AWSConfig(featureRegion))
	for _, name := range []string{"yd-demo-tick-a", "yd-demo-tick-b"} {
		out, err := events.PutRule(ctx, &eventbridge.PutRuleInput{
			Name: aws.String(name), ScheduleExpression: aws.String("rate(1 hour)"), State: ebtypes.RuleStateEnabled,
		})
		if err != nil {
			fail("PutRule "+name, err)
		}
		if _, err := events.TagResource(ctx, &eventbridge.TagResourceInput{
			ResourceARN: out.RuleArn, Tags: []ebtypes.Tag{{Key: aws.String("yd-demo"), Value: aws.String("tick")}},
		}); err != nil {
			fail("TagResource "+name, err)
		}
	}

	// The distribution the cf-origin steps switch: two origins, the default behaviour on "blue".
	edge := ensureEdgeDistribution(ctx, dev, w.Endpoint)

	// The signing keys of the webhooks, in the platform account (the orchestrator's own).
	sm := secretsmanager.NewFromConfig(platform.AWSConfig(featureRegion))
	for name, value := range map[string]string{hookSecretName: hookSecretValue, triggerSecretName: triggerSecretValue, jobTokenSecretName: jobTokenSecretValue} {
		if _, err := sm.CreateSecret(ctx, &secretsmanager.CreateSecretInput{Name: aws.String(name), SecretString: aws.String(value)}); err != nil {
			var exists *smtypes.ResourceExistsException
			if !errors.As(err, &exists) {
				fail("CreateSecret "+name, err)
			}
		}
	}
	return &featureStack{EdgeDistributionID: edge}
}

func ensureEdgeDistribution(ctx context.Context, account *awstest.Account, endpoint string) string {
	const comment = "yd-edge-demo-dev"
	client := cloudfront.NewFromConfig(account.AWSConfig(featureRegion), func(o *cloudfront.Options) {
		o.BaseEndpoint = aws.String(endpoint)
	})
	input := &cloudfront.ListDistributionsInput{}
	for {
		page, err := client.ListDistributions(ctx, input)
		if err != nil {
			panic(fmt.Sprintf("seed feature resources: ListDistributions: %v", err))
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
	origin := func(id string) cftypes.Origin {
		return cftypes.Origin{
			Id: aws.String(id), DomainName: aws.String(id + "-bucket.s3.amazonaws.com"),
			S3OriginConfig: &cftypes.S3OriginConfig{OriginAccessIdentity: aws.String("")},
		}
	}
	out, err := client.CreateDistribution(ctx, &cloudfront.CreateDistributionInput{DistributionConfig: &cftypes.DistributionConfig{
		CallerReference: aws.String(comment + "-" + awstest.RandomSuffix()), Comment: aws.String(comment), Enabled: aws.Bool(true),
		Origins: &cftypes.Origins{Quantity: aws.Int32(2), Items: []cftypes.Origin{origin("blue"), origin("green")}},
		DefaultCacheBehavior: &cftypes.DefaultCacheBehavior{
			TargetOriginId: aws.String("blue"), ViewerProtocolPolicy: cftypes.ViewerProtocolPolicyAllowAll,
			CachePolicyId: aws.String("4135ea2d-6df8-44a3-9df3-4b5a84be39ad"),
		},
	}})
	if err != nil || out.Distribution == nil {
		panic(fmt.Sprintf("seed feature resources: CreateDistribution: %v", err))
	}
	return aws.ToString(out.Distribution.Id)
}

// featureJobs are the job files of the "Feature tests" folder (platform/jobs/features): one small job for each
// step, field and block merged since the demo was written. scripts/demo-new-features.sh runs them all.
var featureJobs = []string{
	"jobs/features/afterwards.yaml",
	"jobs/features/all-skipped.yaml",
	"jobs/features/allow-failure.yaml",
	"jobs/features/approval.yaml",
	"jobs/features/cf-origin.yaml",
	"jobs/features/checkout.yaml",
	"jobs/features/child-approval.yaml",
	"jobs/features/child-fail.yaml",
	"jobs/features/child-slow.yaml",
	"jobs/features/child.yaml",
	"jobs/features/events.yaml",
	"jobs/features/include.yaml",
	"jobs/features/inputs.yaml",
	"jobs/features/lambda.yaml",
	"jobs/features/lifecycle.yaml",
	"jobs/features/log-check.yaml",
	"jobs/features/notify.yaml",
	"jobs/features/output-secret.yaml",
	"jobs/features/outputs.yaml",
	"jobs/features/parent-approval.yaml",
	"jobs/features/parent-cancel.yaml",
	"jobs/features/parent-fail.yaml",
	"jobs/features/parent-pre.yaml",
	"jobs/features/parent.yaml",
	"jobs/features/promote.yaml",
	"jobs/features/retry.yaml",
	"jobs/features/run-task.yaml",
	"jobs/features/scale.yaml",
	"jobs/features/triggers.yaml",
	"jobs/features/workflow.yaml",
}

// featuresEnv switches the feature-test material on. Only deploy/compose/compose.features.yaml sets it: without it the
// demo is the ordinary one (no feature jobs, services, resources or repository).
const featuresEnv = "YUMDRAKE_DEMO_FEATURES"

func featuresRequested(getenv func(string) string) bool { return getenv(featuresEnv) != "" }

// featureOnly says whether a file of the sample platform directory belongs to the feature tests.
func featureOnly(path string) bool {
	return strings.HasPrefix(path, "jobs/features/") || strings.HasPrefix(path, "invalid/") || strings.HasPrefix(path, "expected-valid/") ||
		path == "services/batch.yaml" || path == "services/toolbox.yaml"
}

// demoCommit is the head of the platform repository's main; it differs with the feature material because Yumdrake
// reads a commit once.
func demoCommit(features bool) string {
	if features {
		return demoFeaturesCommit
	}
	return demoMainCommit
}

type demoFolder struct {
	name string
	jobs []string
}

// foldersFor lists the folders of the jobs the demo registers.
func foldersFor(features bool) []demoFolder {
	folders := slices.Clone(demoFolders)
	if features {
		folders = append(folders, demoFolder{"Feature tests", featureJobs})
	}
	return folders
}
