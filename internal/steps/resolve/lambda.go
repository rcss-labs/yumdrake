package resolve

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Check names of lambda-deploy and lambda-invoke; each is followed by " <step name>".
const (
	checkFunctionExists  = "function exists"
	checkQualifierExists = "qualifier exists"
	checkAliasExists     = "alias exists"
	checkPackageType     = "package type matches"
	checkRestorePossible = "restore possible"
)

// IsLambdaNotFound says err is Lambda's answer for a function, alias or version
// that does not exist.
func IsLambdaNotFound(err error) bool {
	var missing *lambdatypes.ResourceNotFoundException
	return errors.As(err, &missing)
}

// LambdaErrorDetail describes a failed Lambda call like ErrorDetail and, for a
// refusal for lack of permission, names the IAM action the role needs.
func LambdaErrorDetail(operation string, err error) string {
	detail := ErrorDetail(operation, err)
	switch ErrorCode(err) {
	case "AccessDeniedException", "AccessDenied", "UnauthorizedOperation":
		detail += ": the deployment role needs " + operation
	}
	return detail
}

// plannedLambda is the function of the service's block, for a step plan.
func (s *serviceRun) plannedLambda(alias string) *manifest.PlannedLambda {
	block := s.t.env.Lambda
	if block == nil {
		return nil
	}
	return &manifest.PlannedLambda{Function: block.Function, Region: block.Region, Alias: alias}
}

// getFunction reads the function (or one qualifier of it) as one logged call.
func (s *serviceRun) getFunction(ctx context.Context, api LambdaAPI, function, qualifier string) (*lambdatypes.FunctionConfiguration, error) {
	var out *lambda.GetFunctionOutput
	subject := function
	if qualifier != "" {
		subject += ":" + qualifier
	}
	err := s.call(ctx, "lambda:GetFunction", subject, func(ctx context.Context) (callErr error) {
		input := &lambda.GetFunctionInput{FunctionName: aws.String(function)}
		if qualifier != "" {
			input.Qualifier = aws.String(qualifier)
		}
		out, callErr = api.GetFunction(ctx, input)
		return callErr
	})
	if err != nil {
		return nil, err
	}
	if out.Configuration == nil {
		return nil, errors.New("lambda:GetFunction answered without a configuration")
	}
	return out.Configuration, nil
}

// lambdaClient finds the Lambda client of the service's function region; ok is
// false after a failed check has been added.
func (s *serviceRun) lambdaClient(ctx context.Context, plan *manifest.StepPlan, checkName string) (LambdaAPI, bool) {
	api, problem := s.lambdaClientIn(ctx, s.t.env.Lambda.Region)
	if api == nil {
		plan.Unreadable = true
		s.add(&s.core, checkName, "failed", problem)
	}
	return api, api != nil
}

// lambdaClientIn is the Lambda client of the run's account in region; the
// problem says why there is none.
func (s *serviceRun) lambdaClientIn(ctx context.Context, region string) (api LambdaAPI, problem string) {
	clients, err := s.r.clientsForAccount(ctx, s.r.run.AWSAccount, region)
	switch {
	case err != nil:
		return nil, ErrorDetail("sign-in", err)
	case clients.Lambda == nil:
		return nil, "this runner has no Lambda client"
	}
	return clients.Lambda, ""
}

// checkFunction reads the function and says whether the plan may go on: it must
// exist and, for a deploy (changing), not be in the middle of an update or be
// still created. A call can be made to a function while it is updated.
func (s *serviceRun) checkFunction(ctx context.Context, api LambdaAPI, step spec.Step, plan *manifest.StepPlan, changing bool) (*lambdatypes.FunctionConfiguration, bool) {
	block := s.t.env.Lambda
	name := checkFunctionExists + " " + step.Name
	fail := func(detail string) (*lambdatypes.FunctionConfiguration, bool) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
		return nil, false
	}
	config, err := s.getFunction(ctx, api, block.Function, "")
	switch {
	case IsLambdaNotFound(err):
		return fail(fmt.Sprintf("function %q does not exist in %s", block.Function, block.Region))
	case err != nil:
		return fail(LambdaErrorDetail("lambda:GetFunction", err))
	case changing && config.LastUpdateStatus == lambdatypes.LastUpdateStatusInProgress:
		return fail(fmt.Sprintf("function %q is being updated now: plan again when the update has finished", block.Function))
	case changing && config.State == lambdatypes.StatePending:
		return fail(fmt.Sprintf("function %q is still being created: plan again when it is active", block.Function))
	}
	s.add(&s.core, name, "passed", fmt.Sprintf("function %s in %s: %s, state %s, last update %s",
		block.Function, block.Region, packageTypeOf(config), orUnknown(string(config.State)), orUnknown(string(config.LastUpdateStatus))))
	return config, true
}

func orUnknown(text string) string {
	if text == "" {
		return "unknown"
	}
	return text
}

// packageTypeOf is "Zip" or "Image"; a function that does not say is a zip function.
func packageTypeOf(config *lambdatypes.FunctionConfiguration) string {
	if config.PackageType == lambdatypes.PackageTypeImage {
		return "Image"
	}
	return "Zip"
}

// planLambdaDeploy checks the function, its alias and the source of a
// lambda-deploy step and pins what a restore and the run need.
func (s *serviceRun) planLambdaDeploy(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	block := s.t.env.Lambda
	api, ok := s.lambdaClient(ctx, plan, checkFunctionExists+" "+step.Name)
	if !ok {
		return
	}
	config, ok := s.checkFunction(ctx, api, step, plan, true)
	if !ok {
		return
	}
	plan.Lambda.PackageType, plan.Lambda.CodeSHA256 = packageTypeOf(config), aws.ToString(config.CodeSha256)

	// The kind of package the step gives must be the kind the function has.
	gives := "Zip"
	if step.From == "" {
		gives = "Image"
	}
	if plan.Lambda.PackageType != gives {
		plan.Unreadable = true
		deployedFrom, stepGives := "a zip", "a container image"
		if plan.Lambda.PackageType == "Image" {
			deployedFrom, stepGives = "a container image", "a zip"
		}
		s.add(&s.core, checkPackageType+" "+step.Name, "failed", fmt.Sprintf("function %q is deployed from %s, but the step gives %s", block.Function, deployedFrom, stepGives))
		return
	}
	s.add(&s.core, checkPackageType+" "+step.Name, "passed", "the step gives a "+strings.ToLower(gives)+", as the function is deployed")

	s.planAlias(ctx, api, step, plan)
	switch {
	case step.From == "":
		s.planFunctionImage(ctx, step, plan)
	case strings.HasPrefix(step.From, "s3://"):
		s.planFunctionObject(ctx, step, plan)
	default:
		s.add(&s.sources, checkSourceReadable+" "+step.Name, "not_verified",
			fmt.Sprintf("%s is made by an earlier step in the run's workspace and is read when the step runs", step.From))
	}
}

// planAlias pins the version the alias points at now: what a restore points it
// back to. A step with no alias cannot be restored and the plan says so.
func (s *serviceRun) planAlias(ctx context.Context, api LambdaAPI, step spec.Step, plan *manifest.StepPlan) {
	block := s.t.env.Lambda
	restorable := checkRestorePossible + " " + step.Name
	if step.Alias == "" {
		s.add(&s.core, restorable, "not_verified", "without alias this step cannot be restored: nothing records which version was live before")
		return
	}
	name := checkAliasExists + " " + step.Name
	var out *lambda.GetAliasOutput
	err := s.call(ctx, "lambda:GetAlias", block.Function+":"+step.Alias, func(ctx context.Context) (callErr error) {
		out, callErr = api.GetAlias(ctx, &lambda.GetAliasInput{FunctionName: aws.String(block.Function), Name: aws.String(step.Alias)})
		return callErr
	})
	switch {
	case IsLambdaNotFound(err):
		plan.Unreadable = true
		s.add(&s.core, name, "failed", fmt.Sprintf("alias %q does not exist on function %q: create it first, Yumdrake does not create aliases", step.Alias, block.Function))
		return
	case err != nil:
		plan.Unreadable = true
		s.add(&s.core, name, "failed", LambdaErrorDetail("lambda:GetAlias", err))
		return
	}
	if splitsTraffic(out) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", splitDetail(block.Function, step.Alias))
		return
	}
	plan.Lambda.AliasVersion = aws.ToString(out.FunctionVersion)
	plan.Lambda.Restorable = true
	s.add(&s.core, name, "passed", fmt.Sprintf("alias %s points at version %s", step.Alias, plan.Lambda.AliasVersion))
	s.add(&s.core, restorable, "passed", fmt.Sprintf("Restore points alias %s back at version %s", step.Alias, plan.Lambda.AliasVersion))
}

// splitsTraffic says the alias sends part of its traffic to a second version: a
// move to one version would drop the split, so Yumdrake does not move it.
func splitsTraffic(alias *lambda.GetAliasOutput) bool {
	return alias.RoutingConfig != nil && len(alias.RoutingConfig.AdditionalVersionWeights) > 0
}

func splitDetail(function, alias string) string {
	return fmt.Sprintf("alias %q of function %q splits traffic between versions; lambda-deploy cannot move it", alias, function)
}

// planFunctionObject checks that the S3 object of a zip is there, in the
// function's own region, and pins its version id or ETag.
func (s *serviceRun) planFunctionObject(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	block := s.t.env.Lambda
	name := checkSourceReadable + " " + step.Name
	fail := func(detail string) {
		plan.Unreadable = true
		s.add(&s.sources, name, "failed", detail)
	}
	location, _ := spec.ParseS3Location(step.From)
	api, bucketRegion, problem := s.s3ReaderIn(ctx, s.r.run.AWSAccount, location.Bucket)
	if api == nil {
		fail(problem)
		return
	}
	if bucketRegion != block.Region {
		fail(fmt.Sprintf("bucket %s is in %s, but function %q is in %s: Lambda reads its code from a bucket in its own region", location.Bucket, bucketRegion, block.Function, block.Region))
		return
	}
	object, found, err := s.headObject(ctx, api, location)
	switch {
	case err != nil:
		fail(ErrorDetail("s3:HeadObject", err))
	case !found:
		fail(step.From + " does not exist")
	default:
		plan.Source = &manifest.PinnedSource{Count: 1, TotalSize: object.Size, Objects: []manifest.PinnedObject{object}}
		pin := "ETag " + object.ETag + "; the bucket gives no version id, so the object is not pinned by version: its ETag is checked again right before the update"
		if object.VersionID != "" {
			pin = "version " + object.VersionID
		}
		s.add(&s.sources, name, "passed", fmt.Sprintf("%d bytes, %s", object.Size, pin))
	}
}

// planFunctionImage pins the digest of the group's version in the service's ECR
// repository, which must be in the function's own region.
func (s *serviceRun) planFunctionImage(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	block := s.t.env.Lambda
	name := checkSourceReadable + " " + step.Name
	fail := func(detail string) {
		plan.Unreadable = true
		s.add(&s.sources, name, "failed", detail)
	}
	if s.t.env.ECRRepository == "" {
		fail("the service has no ecr_repository: a function deployed from an image needs one")
		return
	}
	ref, err := awsx.ParseECRRepository(s.t.env.ECRRepository, s.r.x.d.Options)
	if err != nil {
		fail(err.Error())
		return
	}
	if ref.Region != block.Region {
		fail(fmt.Sprintf("the image repository is in %s, but function %q is in %s: Lambda needs the image in its own region", ref.Region, block.Function, block.Region))
		return
	}
	if len(s.t.promotions) > 0 {
		// The image is not in the repository yet: an ecr-promote step this one
		// needs brings it, and its pinned digest is the one to deploy.
		promote, promoted, problem := s.promotedImage(ctx)
		if problem != "" {
			fail(problem)
			return
		}
		plan.Lambda.Image = s.t.env.ECRRepository + "@" + promoted.Digest
		s.add(&s.sources, name, "passed", fmt.Sprintf("tag %s will be promoted by step %s: %s", s.t.version, promote.Name, promoted.Digest))
		return
	}
	clients, err := s.r.clientsFor(ctx, ref.Region)
	if err != nil {
		fail(ErrorDetail("sign-in", err))
		return
	}
	var out *ecr.DescribeImagesOutput
	err = s.call(ctx, "ecr:DescribeImages", ref.Name+":"+s.t.version, func(ctx context.Context) (callErr error) {
		out, callErr = clients.ECR.DescribeImages(ctx, &ecr.DescribeImagesInput{
			RegistryId: aws.String(ref.Account), RepositoryName: aws.String(ref.Name),
			ImageIds: []ecrtypes.ImageIdentifier{{ImageTag: aws.String(s.t.version)}},
		})
		return callErr
	})
	if IsImageNotFound(err) {
		fail(fmt.Sprintf("no image with tag %s in repository %s", s.t.version, ref.Name))
		return
	}
	if err != nil {
		fail(fmt.Sprintf("tag %s in %s: %s", s.t.version, ref.Name, ErrorDetail("ecr:DescribeImages", err)))
		return
	}
	digest, problem := imageDigestOf(out, ref.Name, s.t.version)
	if problem != "" {
		fail(problem)
		return
	}
	plan.Lambda.Image = s.t.env.ECRRepository + "@" + digest
	s.add(&s.sources, name, "passed", fmt.Sprintf("tag %s is %s", s.t.version, digest))
}

// IsImageNotFound says err is ECR's answer for an image that does not exist.
func IsImageNotFound(err error) bool {
	var missing *ecrtypes.ImageNotFoundException
	return errors.As(err, &missing)
}

// planLambdaInvoke checks that the function, and the qualifier if the step names
// one, exist. The payload is pinned as it was filled in.
func (s *serviceRun) planLambdaInvoke(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	block := s.t.env.Lambda
	api, ok := s.lambdaClient(ctx, plan, checkFunctionExists+" "+step.Name)
	if !ok {
		return
	}
	config, ok := s.checkFunction(ctx, api, step, plan, false)
	if !ok {
		return
	}
	plan.Lambda.PackageType = packageTypeOf(config)
	if step.Qualifier == "" {
		return
	}
	name := checkQualifierExists + " " + step.Name
	if _, err := s.getFunction(ctx, api, block.Function, step.Qualifier); err != nil {
		plan.Unreadable = true
		detail := LambdaErrorDetail("lambda:GetFunction", err)
		if IsLambdaNotFound(err) {
			detail = fmt.Sprintf("qualifier %q does not exist on function %q", step.Qualifier, block.Function)
		}
		s.add(&s.core, name, "failed", detail)
		return
	}
	s.add(&s.core, name, "passed", fmt.Sprintf("%s:%s exists", block.Function, step.Qualifier))
}

// Check names of restore-lambda; each is followed by " <source step name>".
const (
	checkAliasUnchanged  = "alias unchanged"
	checkPreviousVersion = "previous version exists"
)

// restoreLambda plans the restore of one alias move of the run being restored:
// the alias must still point at the version that run set, and the version it
// pointed at before must still exist. The alias is read again when the step
// runs; nothing here is final.
func (s *serviceRun) restoreLambda(ctx context.Context, fn engine.LambdaSource) {
	run := s.t.restore.run
	alias := checkAliasUnchanged + " " + fn.Step
	previous := checkPreviousVersion + " " + fn.Step
	plan := manifest.StepPlan{Name: engine.RestoreLambdaStepName(fn.Step), Use: engine.RestoreLambdaUse, Unreadable: true}
	defer func() { s.svc.Steps = append(s.svc.Steps, plan) }()

	api, problem := s.lambdaClientIn(ctx, fn.Region)
	if api == nil {
		s.add(&s.core, alias, "failed", problem)
		return
	}
	pin := &manifest.RestoreLambda{SourceRun: run, SourceStep: fn.Step, Function: fn.Function, Region: fn.Region, Alias: fn.Alias, BackTo: fn.From, SetVersion: fn.To}
	plan.RestoreLambda = pin
	var out *lambda.GetAliasOutput
	err := s.call(ctx, "lambda:GetAlias", fn.Function+":"+fn.Alias, func(ctx context.Context) (callErr error) {
		out, callErr = api.GetAlias(ctx, &lambda.GetAliasInput{FunctionName: aws.String(fn.Function), Name: aws.String(fn.Alias)})
		return callErr
	})
	switch {
	case IsLambdaNotFound(err):
		s.add(&s.core, alias, "failed", fmt.Sprintf("alias %q of function %q no longer exists", fn.Alias, fn.Function))
		return
	case err != nil:
		s.add(&s.core, alias, "failed", LambdaErrorDetail("lambda:GetAlias", err))
		return
	}
	pin.AliasNow = aws.ToString(out.FunctionVersion)
	if pin.AliasNow != fn.To {
		s.add(&s.core, alias, "failed", fmt.Sprintf("alias %q points at version %s now, not at version %s that run #%d set: it was changed since, so it is left as it is", fn.Alias, pin.AliasNow, fn.To, run))
		return
	}
	if splitsTraffic(out) {
		s.add(&s.core, alias, "failed", splitDetail(fn.Function, fn.Alias))
		return
	}
	s.add(&s.core, alias, "passed", fmt.Sprintf("alias %s still points at version %s, which run #%d set", fn.Alias, fn.To, run))

	if _, err := s.getFunction(ctx, api, fn.Function, fn.From); err != nil {
		detail := LambdaErrorDetail("lambda:GetFunction", err)
		if IsLambdaNotFound(err) {
			detail = fmt.Sprintf("version %s of function %q no longer exists", fn.From, fn.Function)
		}
		s.add(&s.core, previous, "failed", detail)
		return
	}
	s.add(&s.core, previous, "passed", fmt.Sprintf("version %s of %s exists; Restore points alias %s back at it", fn.From, fn.Function, fn.Alias))
	plan.Unreadable = false
}
