package resolve

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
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

// plannedLambdaDeploy is what a lambda-deploy plan starts from: the one
// function of a block with function:, or every function of a block with
// functions: (a deploy takes no subset), in the order of the block.
func (s *serviceRun) plannedLambdaDeploy(alias string) (one *manifest.PlannedLambda, several []manifest.PlannedLambda) {
	block := s.t.env.Lambda
	if block == nil || !block.Multi() {
		return s.plannedLambda(alias), nil
	}
	for _, name := range block.Names() {
		several = append(several, manifest.PlannedLambda{Function: name, Region: block.Region, Alias: alias})
	}
	return nil, several
}

// plannedLambdaInvoke is the function a lambda-invoke calls: the block's one,
// or on a service with several functions the one the step names. nil when the
// step does not name exactly one function of the block (the plan then fails).
func (s *serviceRun) plannedLambdaInvoke(step spec.Step) *manifest.PlannedLambda {
	block := s.t.env.Lambda
	if block == nil || !block.Multi() {
		return s.plannedLambda("")
	}
	if name, ok := invokedFunction(step, block); ok {
		return &manifest.PlannedLambda{Function: name, Region: block.Region}
	}
	return nil
}

// invokedFunction is the function of a several-function block a lambda-invoke
// step names with function:; ok is false unless that is exactly one of the block's.
func invokedFunction(step spec.Step, block *spec.LambdaBlock) (name string, ok bool) {
	if step.Lambda == nil || len(step.Lambda.Functions) != 1 {
		return "", false
	}
	name = step.Lambda.Functions[0]
	return name, slices.Contains(block.Names(), name)
}

// functionLabel names the functions of a plan in a sentence: `function "a"`, or
// `functions "a", "b"` with the verb that goes with it.
func functionLabel(names []string) (label, is string) {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = fmt.Sprintf("%q", name)
	}
	if len(names) == 1 {
		return "function " + quoted[0], "is"
	}
	return "the functions " + strings.Join(quoted, ", "), "are"
}

// lambdaPlanTargets are the planned functions of a deploy plan: the one, or
// each of several, as pointers into the plan so a check can pin what it read.
func lambdaPlanTargets(plan *manifest.StepPlan) []*manifest.PlannedLambda {
	if len(plan.Lambdas) == 0 {
		return []*manifest.PlannedLambda{plan.Lambda}
	}
	out := make([]*manifest.PlannedLambda, len(plan.Lambdas))
	for i := range plan.Lambdas {
		out[i] = &plan.Lambdas[i]
	}
	return out
}

// lambdaCheckName is the name of a check about one function: base and step
// name, and when the plan holds several functions (plan.Lambdas) the function.
func lambdaCheckName(base string, step spec.Step, plan *manifest.StepPlan, function string) string {
	name := base + " " + step.Name
	if len(plan.Lambdas) > 0 {
		name += " " + function
	}
	return name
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
func (s *serviceRun) checkFunction(ctx context.Context, api LambdaAPI, step spec.Step, plan *manifest.StepPlan, function string, changing bool) (*lambdatypes.FunctionConfiguration, bool) {
	block := s.t.env.Lambda
	name := lambdaCheckName(checkFunctionExists, step, plan, function)
	fail := func(detail string) (*lambdatypes.FunctionConfiguration, bool) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
		return nil, false
	}
	config, err := s.getFunction(ctx, api, function, "")
	switch {
	case IsLambdaNotFound(err):
		return fail(fmt.Sprintf("function %q does not exist in %s", function, block.Region))
	case err != nil:
		return fail(LambdaErrorDetail("lambda:GetFunction", err))
	case changing && config.LastUpdateStatus == lambdatypes.LastUpdateStatusInProgress:
		return fail(fmt.Sprintf("function %q is being updated now: plan again when the update has finished", function))
	case changing && config.State == lambdatypes.StatePending:
		return fail(fmt.Sprintf("function %q is still being created: plan again when it is active", function))
	}
	s.add(&s.core, name, "passed", fmt.Sprintf("function %s in %s: %s, state %s, last update %s",
		function, block.Region, packageTypeOf(config), orUnknown(string(config.State)), orUnknown(string(config.LastUpdateStatus))))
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

// planLambdaDeploy checks the functions, their aliases and the source of a
// lambda-deploy step and pins what a restore and the run need. A service with
// several functions gets every check once per function (named with the
// function); the source is checked once.
func (s *serviceRun) planLambdaDeploy(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	block := s.t.env.Lambda
	api, ok := s.lambdaClient(ctx, plan, checkFunctionExists+" "+step.Name)
	if !ok {
		return
	}
	targets := lambdaPlanTargets(plan)
	configs := make([]*lambdatypes.FunctionConfiguration, len(targets))
	allExist := true
	for i, target := range targets {
		config, ok := s.checkFunction(ctx, api, step, plan, target.Function, true)
		if !ok {
			allExist = false
			continue
		}
		configs[i] = config
		target.PackageType, target.CodeSHA256 = packageTypeOf(config), aws.ToString(config.CodeSha256)
	}
	if !allExist {
		return
	}

	// One package goes to every function, so they must all be of one kind.
	if block.Multi() && !s.sameLambdaPackageType(step, plan, targets) {
		return
	}
	// The kind of package the step gives must be the kind the functions have.
	gives := "Zip"
	if step.From == "" {
		gives = "Image"
	}
	for _, target := range targets {
		name := lambdaCheckName(checkPackageType, step, plan, target.Function)
		if target.PackageType != gives {
			plan.Unreadable = true
			deployedFrom, stepGives := "a zip", "a container image"
			if target.PackageType == "Image" {
				deployedFrom, stepGives = "a container image", "a zip"
			}
			s.add(&s.core, name, "failed", fmt.Sprintf("function %q is deployed from %s, but the step gives %s", target.Function, deployedFrom, stepGives))
			continue
		}
		s.add(&s.core, name, "passed", "the step gives a "+strings.ToLower(gives)+", as the function is deployed")
	}
	if plan.Unreadable {
		return
	}

	for _, target := range targets {
		s.planAlias(ctx, api, step, plan, target)
	}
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

// sameLambdaPackageType fails the plan, with the kind of each function, when
// the functions of the service are not all zip or all image functions.
func (s *serviceRun) sameLambdaPackageType(step spec.Step, plan *manifest.StepPlan, targets []*manifest.PlannedLambda) bool {
	first := targets[0].PackageType
	same := true
	kinds := make([]string, len(targets))
	for i, target := range targets {
		same = same && target.PackageType == first
		kinds[i] = fmt.Sprintf("%s: %s", target.Function, target.PackageType)
	}
	if same {
		return true
	}
	plan.Unreadable = true
	s.add(&s.core, checkPackageType+" "+step.Name, "failed",
		"the functions are deployed from different kinds of package ("+strings.Join(kinds, ", ")+"), but a lambda-deploy step gives one package to every function")
	return false
}

// planAlias pins the version the alias points at now: what a restore points it
// back to. A step with no alias cannot be restored and the plan says so.
func (s *serviceRun) planAlias(ctx context.Context, api LambdaAPI, step spec.Step, plan *manifest.StepPlan, target *manifest.PlannedLambda) {
	function := target.Function
	restorable := lambdaCheckName(checkRestorePossible, step, plan, function)
	if step.Alias == "" {
		s.add(&s.core, restorable, "not_verified", "without alias this step cannot be restored: nothing records which version was live before")
		return
	}
	name := lambdaCheckName(checkAliasExists, step, plan, function)
	var out *lambda.GetAliasOutput
	err := s.call(ctx, "lambda:GetAlias", function+":"+step.Alias, func(ctx context.Context) (callErr error) {
		out, callErr = api.GetAlias(ctx, &lambda.GetAliasInput{FunctionName: aws.String(function), Name: aws.String(step.Alias)})
		return callErr
	})
	switch {
	case IsLambdaNotFound(err):
		plan.Unreadable = true
		s.add(&s.core, name, "failed", fmt.Sprintf("alias %q does not exist on function %q: create it first, Yumdrake does not create aliases", step.Alias, function))
		return
	case err != nil:
		plan.Unreadable = true
		s.add(&s.core, name, "failed", LambdaErrorDetail("lambda:GetAlias", err))
		return
	}
	if splitsTraffic(out) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", splitDetail(function, step.Alias))
		return
	}
	target.AliasVersion = aws.ToString(out.FunctionVersion)
	target.Restorable = true
	s.add(&s.core, name, "passed", fmt.Sprintf("alias %s points at version %s", step.Alias, target.AliasVersion))
	s.add(&s.core, restorable, "passed", fmt.Sprintf("Restore points alias %s back at version %s", step.Alias, target.AliasVersion))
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
	functions, is := functionLabel(block.Names())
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
		fail(fmt.Sprintf("bucket %s is in %s, but %s %s in %s: Lambda reads its code from a bucket in its own region", location.Bucket, bucketRegion, functions, is, block.Region))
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
	functions, is := functionLabel(block.Names())
	setImage := func(image string) {
		for _, target := range lambdaPlanTargets(plan) {
			target.Image = image
		}
	}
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
		fail(fmt.Sprintf("the image repository is in %s, but %s %s in %s: Lambda needs the image in its own region", ref.Region, functions, is, block.Region))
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
		setImage(s.t.env.ECRRepository + "@" + promoted.Digest)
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
	setImage(s.t.env.ECRRepository + "@" + digest)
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
	if plan.Lambda == nil { // a service with several functions, and the step does not name exactly one
		plan.Unreadable = true
		s.add(&s.core, checkFunctionExists+" "+step.Name, "failed",
			"this service has several functions: name one with function:")
		return
	}
	api, ok := s.lambdaClient(ctx, plan, checkFunctionExists+" "+step.Name)
	if !ok {
		return
	}
	function := plan.Lambda.Function
	config, ok := s.checkFunction(ctx, api, step, plan, function, false)
	if !ok {
		return
	}
	plan.Lambda.PackageType = packageTypeOf(config)
	if step.Qualifier == "" {
		return
	}
	name := checkQualifierExists + " " + step.Name
	if _, err := s.getFunction(ctx, api, function, step.Qualifier); err != nil {
		plan.Unreadable = true
		detail := LambdaErrorDetail("lambda:GetFunction", err)
		if IsLambdaNotFound(err) {
			detail = fmt.Sprintf("qualifier %q does not exist on function %q", step.Qualifier, function)
		}
		s.add(&s.core, name, "failed", detail)
		return
	}
	s.add(&s.core, name, "passed", fmt.Sprintf("%s:%s exists", function, step.Qualifier))
}

// Check names of restore-lambda; each is followed by " <source step name>".
const (
	checkAliasUnchanged  = "alias unchanged"
	checkPreviousVersion = "previous version exists"
)

// restoreLambdas plans the restore of the alias moves of the run being
// restored, one restore-lambda step per source step: with the one RestoreLambda
// when the step moved one function's alias, with RestoreLambdas (in the order
// of the service's block) when it moved several.
func (s *serviceRun) restoreLambdas(ctx context.Context, moves []engine.LambdaSource) {
	var order []string
	byStep := map[string][]engine.LambdaSource{}
	for _, move := range moves {
		if _, seen := byStep[move.Step]; !seen {
			order = append(order, move.Step)
		}
		byStep[move.Step] = append(byStep[move.Step], move)
	}
	for _, step := range order {
		group := byStep[step]
		if len(group) == 1 {
			s.restoreLambda(ctx, group[0])
			continue
		}
		s.restoreSeveralLambdas(ctx, step, s.inBlockOrder(step, group))
	}
}

// inBlockOrder sorts the moves of one source step by the order its plan listed
// the functions in (the order of the service's block); a function the plan does
// not list goes last, by name. A restore has no lambda block of its own: the
// plan of the run it restores is where that order is recorded.
func (s *serviceRun) inBlockOrder(sourceStep string, moves []engine.LambdaSource) []engine.LambdaSource {
	var planned []string
	for _, step := range s.t.restore.service.Steps {
		if step.Name != sourceStep {
			continue
		}
		for _, target := range step.LambdaTargets() {
			planned = append(planned, target.Function)
		}
	}
	position := func(move engine.LambdaSource) int {
		if i := slices.Index(planned, move.Function); i >= 0 {
			return i
		}
		return len(planned)
	}
	sorted := slices.Clone(moves)
	slices.SortStableFunc(sorted, func(a, b engine.LambdaSource) int {
		if d := position(a) - position(b); d != 0 {
			return d
		}
		return strings.Compare(a.Function, b.Function)
	})
	return sorted
}

// restoreLambda plans the restore of one alias move of the run being restored:
// the alias must still point at the version that run set, and the version it
// pointed at before must still exist. The alias is read again when the step
// runs; nothing here is final.
func (s *serviceRun) restoreLambda(ctx context.Context, fn engine.LambdaSource) {
	plan := manifest.StepPlan{Name: engine.RestoreLambdaStepName(fn.Step), Use: engine.RestoreLambdaUse, Unreadable: true}
	defer func() { s.svc.Steps = append(s.svc.Steps, plan) }()
	pin, ok := s.restoreOneLambda(ctx, fn, "")
	plan.RestoreLambda = pin
	plan.Unreadable = !ok
}

// restoreSeveralLambdas is restoreLambda for a source step that moved the
// aliases of several functions: every function is checked (its checks are
// named with the function) and one step points them all back.
func (s *serviceRun) restoreSeveralLambdas(ctx context.Context, sourceStep string, moves []engine.LambdaSource) {
	plan := manifest.StepPlan{Name: engine.RestoreLambdaStepName(sourceStep), Use: engine.RestoreLambdaUse}
	for _, fn := range moves {
		pin, ok := s.restoreOneLambda(ctx, fn, " "+fn.Function)
		if pin != nil {
			plan.RestoreLambdas = append(plan.RestoreLambdas, *pin)
		}
		plan.Unreadable = plan.Unreadable || !ok
	}
	s.svc.Steps = append(s.svc.Steps, plan)
}

// restoreOneLambda checks one function of a restore-lambda step; suffix ends
// the name of each of its checks. The pin is nil when the function could not
// be read at all; ok says the restore may go ahead for it.
func (s *serviceRun) restoreOneLambda(ctx context.Context, fn engine.LambdaSource, suffix string) (pin *manifest.RestoreLambda, ok bool) {
	run := s.t.restore.run
	alias := checkAliasUnchanged + " " + fn.Step + suffix
	previous := checkPreviousVersion + " " + fn.Step + suffix

	api, problem := s.lambdaClientIn(ctx, fn.Region)
	if api == nil {
		s.add(&s.core, alias, "failed", problem)
		return nil, false
	}
	pin = &manifest.RestoreLambda{SourceRun: run, SourceStep: fn.Step, Function: fn.Function, Region: fn.Region, Alias: fn.Alias, BackTo: fn.From, SetVersion: fn.To, BackToWeights: fn.FromWeights}
	var out *lambda.GetAliasOutput
	err := s.call(ctx, "lambda:GetAlias", fn.Function+":"+fn.Alias, func(ctx context.Context) (callErr error) {
		out, callErr = api.GetAlias(ctx, &lambda.GetAliasInput{FunctionName: aws.String(fn.Function), Name: aws.String(fn.Alias)})
		return callErr
	})
	switch {
	case IsLambdaNotFound(err):
		s.add(&s.core, alias, "failed", fmt.Sprintf("alias %q of function %q no longer exists", fn.Alias, fn.Function))
		return pin, false
	case err != nil:
		s.add(&s.core, alias, "failed", LambdaErrorDetail("lambda:GetAlias", err))
		return pin, false
	}
	pin.AliasNow = aws.ToString(out.FunctionVersion)
	if pin.AliasNow != fn.To {
		s.add(&s.core, alias, "failed", fmt.Sprintf("alias %q points at version %s now, not at version %s that run #%d set: it was changed since, so it is left as it is", fn.Alias, pin.AliasNow, fn.To, run))
		return pin, false
	}
	if splitsTraffic(out) {
		s.add(&s.core, alias, "failed", splitDetail(fn.Function, fn.Alias))
		return pin, false
	}
	s.add(&s.core, alias, "passed", fmt.Sprintf("alias %s still points at version %s, which run #%d set", fn.Alias, fn.To, run))

	// The version the alias goes back to, and each version of its weights.
	versions := []string{fn.From}
	for _, version := range sortedVersions(fn.FromWeights) {
		versions = append(versions, version)
	}
	for _, version := range versions {
		if _, err := s.getFunction(ctx, api, fn.Function, version); err != nil {
			detail := LambdaErrorDetail("lambda:GetFunction", err)
			if IsLambdaNotFound(err) {
				detail = fmt.Sprintf("version %s of function %q no longer exists", version, fn.Function)
			}
			s.add(&s.core, previous, "failed", detail)
			return pin, false
		}
	}
	if len(fn.FromWeights) == 0 {
		s.add(&s.core, previous, "passed", fmt.Sprintf("version %s of %s exists; Restore points alias %s back at it", fn.From, fn.Function, fn.Alias))
		return pin, true
	}
	var split []string
	for _, version := range sortedVersions(fn.FromWeights) {
		split = append(split, fmt.Sprintf("%s with %s%%", version, strconv.FormatFloat(fn.FromWeights[version]*100, 'f', -1, 64)))
	}
	s.add(&s.core, previous, "passed", fmt.Sprintf("version %s of %s and the versions of its split exist; Restore points alias %s back at version %s, with version %s",
		fn.From, fn.Function, fn.Alias, fn.From, strings.Join(split, ", version ")))
	return pin, true
}

// sortedVersions are the versions of an alias's weights, in order.
func sortedVersions(weights map[string]float64) []string {
	versions := make([]string, 0, len(weights))
	for version := range weights {
		versions = append(versions, version)
	}
	slices.Sort(versions)
	return versions
}
