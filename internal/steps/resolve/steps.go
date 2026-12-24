package resolve

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Check names of the generic actions; each is followed by " <step name>".
const (
	checkWorkspace            = "workspace configured"
	checkRunCode              = "run-code is configured"
	checkSecrets              = "secrets defined"
	checkSecretRotation       = "secrets rotated"
	checkPlaceholders         = "placeholders"
	checkSourceReadable       = "source readable"
	checkDestinationReachable = "destination reachable"
	checkTargetListed         = "target listed"
	checkVersionExists        = "version exists"
	checkDistributionExists   = "distribution exists"
)

// S3Lister is the listing half of an S3 client.
type S3Lister interface {
	ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, opts ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
}

// MaxListedObjects bounds how many objects a plan lists under one prefix.
const MaxListedObjects = 100000

// planSteps resolves the steps of the service's group that use the generic
// actions: it fills in their placeholders, records the result in the manifest
// and reads and checks the S3 side of the ones that have one, with the
// credential of the account each side names.
func (s *serviceRun) planSteps(ctx context.Context) {
	if len(s.t.steps) == 0 {
		return
	}
	values := s.placeholderValues()
	// A step the service has no block for, or whose when is false for it, is
	// not planned: it needs no workspace, runner, account or source.
	var steps []spec.Step
	for _, step := range s.t.steps {
		runs, err := step.RunsFor(s.t.env, values)
		if err != nil {
			s.add(&s.core, checkPlaceholders+" "+step.Name, "failed", err.Error())
			s.svc.Steps = append(s.svc.Steps, manifest.StepPlan{Name: step.Name, Use: step.Use, Do: step.Do, OnFailure: step.OnFailure, Phase: planPhase(step), Unreadable: true})
			continue
		}
		if runs {
			steps = append(steps, step)
		}
	}
	steps = s.recordStepsInNeedsOrder(steps)
	for _, step := range steps {
		if step.UsesWorkspace() && s.r.x.d.WorkspaceBucket == "" {
			s.add(&s.core, checkWorkspace, "failed", "step "+step.Name+" uses the run workspace, but YUMDRAKE_WORKSPACE_BUCKET is not set on the runner")
			break
		}
	}
	for _, step := range steps {
		// A step with run_in uses its run location, not the runner's own settings.
		if step.Use != "run-code" || step.RunIn != "" {
			continue
		}
		if missing := s.r.x.d.RunCodeMissing; len(missing) > 0 {
			s.add(&s.core, checkRunCode, "failed", "step "+step.Name+" runs code in a one-off task, but these runner settings are not set: "+strings.Join(missing, ", "))
		} else {
			s.add(&s.core, checkRunCode, "passed", "the runner can start one-off tasks for the run-code steps")
		}
		break
	}
	slackValues := escapedValues(values)
	for _, step := range steps {
		name := checkPlaceholders + " " + step.Name
		stepValues := values
		if step.Use == "slack-message" {
			stepValues = slackValues // a var must not be able to mention or link
		}
		// A health step takes its address from the service's block, so the block's
		// text gets the same filling in and checks as a url written on the step.
		expanded, err := step.WithHealth(s.t.env.Health).Expand(stepValues)
		if err == nil && step.Use == spec.ActionHTTPRequest {
			expanded, err = fillHTTPRequest(step, expanded, stepValues)
		}
		if err != nil {
			s.add(&s.core, name, "failed", err.Error())
			s.svc.Steps = append(s.svc.Steps, manifest.StepPlan{Name: step.Name, Use: step.Use, Do: step.Do, OnFailure: step.OnFailure, Phase: planPhase(step), Unreadable: true})
			continue
		}
		if problems := expanded.CheckExpanded(); len(problems) > 0 {
			s.add(&s.core, name, "failed", strings.Join(problems, "; "))
			s.svc.Steps = append(s.svc.Steps, manifest.StepPlan{Name: step.Name, Use: step.Use, Do: step.Do, OnFailure: step.OnFailure, Phase: planPhase(step), Unreadable: true})
			continue
		}
		plan := s.stepPlanOf(expanded)
		if step.Use == "slack-message" {
			// What an approver reads has the values as they are; what is sent has them escaped.
			if shown, err := step.Expand(values); err == nil && shown.Text != plan.Text {
				plan.TextShown = shown.Text
			}
		}
		if step.Use == "run-code" && step.RunIn != "" {
			s.planRunLocation(ctx, expanded, &plan)
		}
		if (step.Use == "run-code" || step.Use == spec.ActionHTTPRequest) && len(step.Secrets) > 0 {
			s.planSecrets(ctx, expanded, &plan)
		}
		switch {
		case step.Use == "s3-action" && step.Do == "get":
			s.planGet(ctx, expanded, &plan)
		case step.Use == "git-checkout":
			s.planCheckout(ctx, expanded, &plan)
		case step.Use == "github-workflow":
			s.planWorkflow(ctx, expanded, &plan)
		case spec.IsTerraDuckTel(step.Use):
			s.planTerraDuckTel(ctx, expanded, &plan)
		case step.Use == "ecr-promote":
			s.planPromote(ctx, expanded, &plan)
		case step.Use == spec.UseSnykCheck:
			s.planSnykCheck(ctx, expanded, &plan)
		case step.Use == "s3-action" && step.Do == "put":
			s.planDestination(ctx, expanded, &plan)
		case step.Use == "s3-publish":
			s.planPublish(ctx, expanded, &plan)
		case step.Use == "cf-invalidation":
			s.planInvalidation(ctx, expanded, &plan)
		case step.Use == "cf-origin":
			s.planOrigin(ctx, expanded, &plan)
		case step.Use == "route53-record":
			s.planRecord(ctx, expanded, &plan)
		case step.Use == "s3-action" && step.Do == "delete":
			s.planDelete(ctx, expanded, &plan)
		case step.Use == "ec2-action":
			s.planInstances(ctx, expanded, &plan)
		case step.Use == "rds-action":
			s.planDatabases(ctx, expanded, &plan)
		case step.Use == "ssm-command":
			s.planCommand(ctx, expanded, &plan)
		case step.Use == "asg-action":
			s.planGroups(ctx, expanded, &plan)
		case step.Use == "lambda-deploy":
			s.planLambdaDeploy(ctx, expanded, &plan)
		case step.Use == "lambda-invoke":
			s.planLambdaInvoke(ctx, expanded, &plan)
		case step.Use == spec.ActionLambdaAlias:
			s.planLambdaAlias(ctx, expanded, &plan)
		case step.Use == spec.ActionLambdaShift:
			s.planLambdaShift(ctx, expanded, &plan)
		case step.Use == spec.ActionLambdaCheck:
			s.planLambdaCheck(ctx, expanded, &plan)
		case step.Use == "events-rule":
			s.planRules(ctx, expanded, &plan)
		case step.Use == "ecs-scale":
			s.planScale(expanded, &plan)
		case step.Use == "ecs-run-task":
			s.planRunTask(expanded, &plan)
		case spec.IsTerragrunt(step.Use):
			s.planTerragrunt(ctx, expanded, &plan)
		case spec.IsHelm(step.Use):
			s.planHelm(ctx, expanded, &plan)
		case spec.IsK8s(step.Use):
			s.planK8s(ctx, expanded, &plan)
		case spec.IsEKS(step.Use):
			s.planEKS(ctx, expanded, &plan)
		case step.Use == "log-check":
			s.planLogCheck(&plan)
		case step.Use == spec.ActionHTTPRequest:
			s.planHTTPRequest(ctx, expanded, step, &plan)
		}
		s.svc.Steps = append(s.svc.Steps, plan)
	}
}

// planSecrets looks up each secret a run-code step names and pins its ARN in
// the step's plan. It reads references only: the value is never fetched here,
// and the log line names the variable and the secret, nothing else.
func (s *serviceRun) planSecrets(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	name := checkSecrets + " " + step.Name
	d := s.r.x.d
	if d.SecretsAccount == "" {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", "the step uses secrets, but YUMDRAKE_SECRETS_ACCOUNT is not set on the runner")
		return
	}
	// A step may only use a secret of the account its task runs in.
	taskAccount := d.SecretsAccount
	if step.RunIn != "" {
		taskAccount = s.r.run.AWSAccount
	}
	now := time.Now()
	if d.Now != nil {
		now = d.Now()
	}
	var lines, problems, overdue []string
	seenOverdue := map[string]bool{}
	var pinned []manifest.PlannedSecret
	for _, env := range sortedKeys(step.Secrets) {
		secretName := step.Secrets[env]
		if d.SecretByName == nil {
			problems = append(problems, fmt.Sprintf("secret %q cannot be looked up on this runner", secretName))
			continue
		}
		secret, err := d.SecretByName(ctx, secretName)
		switch {
		case errors.Is(err, store.ErrNotFound):
			problems = append(problems, fmt.Sprintf("secret %q is not defined in Admin, Secrets", secretName))
		case err != nil:
			problems = append(problems, fmt.Sprintf("secret %q could not be read", secretName))
		default:
			secretAccount, wellFormed := store.SecretARNAccount(secret.ARN)
			if !wellFormed {
				secretAccount = taskAccount // the shape problem below is the one to report
			}
			if problem := store.SecretTaskAccountProblem(secretName, secretAccount, step.Name, taskAccount, d.SecretsAccount); problem != "" {
				problems = append(problems, problem)
				continue
			}
			if problem := store.SecretARNProblem(secret.ARN, secretAccount, d.SecretsPrefix); problem != "" {
				problems = append(problems, fmt.Sprintf("secret %q is not usable here: %s", secretName, problem))
				continue
			}
			pinned = append(pinned, manifest.PlannedSecret{Env: env, Name: secretName, ARN: secret.ARN})
			lines = append(lines, env+" ← secret "+secretName)
			if store.SecretOverdue(secret, now) && !seenOverdue[secretName] {
				seenOverdue[secretName] = true
				overdue = append(overdue, fmt.Sprintf("secret %q was due for rotation on %s", secretName, secret.RotateBy.Format(time.DateOnly)))
			}
		}
	}
	if len(problems) > 0 {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", strings.Join(problems, "; "))
		return
	}
	plan.Secrets = pinned
	s.add(&s.core, name, "passed", strings.Join(lines, "; "))
	if len(overdue) > 0 {
		s.add(&s.core, checkSecretRotation+" "+step.Name, "warning", strings.Join(overdue, "; ")+". Rotate it in AWS Secrets Manager and mark it rotated in Secrets; the run is not blocked")
	}
}

// escapedValues is values with every one escaped for Slack.
func escapedValues(values map[string]string) map[string]string {
	escaped := make(map[string]string, len(values))
	for name, value := range values {
		escaped[name] = notify.EscapeSlack(value)
	}
	return escaped
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// stepPlanOf records the resolved fields of a filled-in step, with the
// effective account of each S3 side.
func (s *serviceRun) stepPlanOf(step spec.Step) manifest.StepPlan {
	own := s.r.run.AWSAccount
	orOwn := func(account string) string {
		if account == "" {
			return own
		}
		return account
	}
	plan := manifest.StepPlan{Name: step.Name, Use: step.Use, Do: step.Do, FillIn: step.OutputFields(), OnFailure: step.OnFailure, Phase: planPhase(step), AllowFailure: step.AllowFailure}
	if step.Retry != nil {
		plan.Retry = &manifest.PlannedRetry{Attempts: step.Retry.Attempts, Wait: step.Retry.Wait}
	}
	if step.Batch != nil {
		plan.Batch = &manifest.PlannedBatch{Size: step.Batch.Size, Wait: step.Batch.Wait}
	}
	switch step.Use {
	case "s3-action":
		switch step.Do {
		case "get":
			plan.From, plan.FromAccount, plan.To = step.From, orOwn(step.FromAccount), step.To
		case "put":
			plan.From, plan.To, plan.ToAccount = step.From, step.To, orOwn(step.ToAccount)
		case "delete":
			plan.Target, plan.Account, plan.MaxObjects = step.Target, orOwn(step.Account), step.EffectiveMaxObjects()
		}
	case "git-checkout":
		plan.Repo, plan.Ref, plan.To = step.Repo, step.Ref, step.To
	case "github-workflow":
		plan.Repo, plan.Workflow, plan.Ref, plan.Inputs = step.Repo, step.Workflow, step.Ref, step.Inputs
	case "ecr-promote":
		plan.From, plan.FromAccount, plan.Tag, plan.To = step.From, orOwn(step.FromAccount), step.Tag, s.t.env.ECRRepository
		plan.FromRegion = step.FromRegion
		if ref, err := awsx.ParseECRRepository(s.t.env.ECRRepository, s.r.x.d.Options); err == nil && plan.FromRegion == "" {
			plan.FromRegion = ref.Region
		}
		for _, region := range step.PromoteExtraRegions(s.t.env.ECRRepository) {
			if uri, ok := spec.PromoteRegionURI(s.t.env.ECRRepository, region); ok {
				plan.Regions = append(plan.Regions, manifest.PromoteRegion{Region: region, To: uri})
			}
		}
		plan.Scan = scanPlanOf(step.Scan)
		plan.Signing = signingPlanOf(step.SignedBy)
	case spec.UseSnykCheck:
		plan.Scan = scanPlanOf(step.Scan)
		if plan.Scan != nil {
			plan.Scan.Gate.Sources = []string{manifest.ScanSourceSnyk}
		}
	case "slack-message":
		plan.Channel, plan.Text = step.Channel, step.Text
	case "run-code":
		sum := sha256.Sum256([]byte(step.Code))
		plan.Image, plan.CodeSHA256, plan.Path, plan.Keep, plan.Env = step.Image, hex.EncodeToString(sum[:]), step.Path, step.Keep, step.Env
		plan.CPU, plan.Memory = step.EffectiveCPU(), step.EffectiveMemory()
		plan.Cache = step.Cache != nil && *step.Cache
	case "s3-publish":
		deletes := step.PublishDeletes()
		plan.From, plan.To, plan.ToAccount = step.From, step.To, orOwn(step.ToAccount)
		plan.Delete, plan.Last, plan.AllowShrink = &deletes, step.PublishLast(), step.AllowShrink != nil && *step.AllowShrink
		plan.ReplaceAll = step.ReplaceAll != nil && *step.ReplaceAll
		for _, rule := range step.CacheControl {
			plan.CacheControl = append(plan.CacheControl, manifest.CacheHeader{Match: rule.Match, Value: rule.Value})
		}
	case "cf-invalidation":
		plan.Distribution, plan.Distributions, plan.Paths = step.Distribution, slices.Clone(step.Distributions), step.EffectiveInvalidationPaths()
	case "cf-origin":
		plan.Distribution = step.Distribution
	case "route53-record":
		plan.Route53 = &manifest.PlannedRecord{Zone: step.Zone, Account: orOwn(step.ZoneAccount), Name: step.Record, Type: step.EffectiveRecordType(), Mode: step.RecordMode()}
	case "verify":
		plan.URL, plan.ExpectStatus, plan.ExpectText, plan.Health = step.URL, step.EffectiveExpectStatus(), step.ExpectText, step.Health
	case "ec2-action", "ssm-command":
		if selector := s.t.env.EC2; selector != nil {
			plan.Region, plan.Tags = selector.Region, selector.Tags
		}
	case "rds-action":
		if selector := s.t.env.RDS; selector != nil {
			plan.Region, plan.Tags = selector.Region, selector.Tags
		}
	case "events-rule":
		if selector := s.t.env.Events; selector != nil {
			plan.Region, plan.Tags, plan.Bus = selector.Region, selector.Tags, selector.BusName()
		}
	case "ecs-run-task":
		plan.Command, plan.Entrypoint, plan.Container = step.Command, step.Entrypoint, step.Container
	case "log-check":
		plan.Pattern, plan.MaxMatches, plan.Watch = step.Pattern, step.MaxMatches(), step.Watch
	case "ecs-scale":
		plan.Set = &manifest.GroupSizes{Min: sizeOf(step.Min), Max: sizeOf(step.Max), Desired: sizeOf(step.Desired)}
	case "lambda-deploy":
		plan.From = step.From
		plan.Lambda, plan.Lambdas = s.plannedLambdaDeploy(step.Alias)
	case "lambda-invoke":
		plan.Payload, plan.Qualifier, plan.ExpectText = step.EffectivePayload(), step.Qualifier, step.ExpectText
		plan.Lambda = s.plannedLambdaInvoke(step)
	case spec.ActionLambdaAlias, spec.ActionLambdaShift:
		// the functions, and the alias each is pinned at, are filled by the plan of the step
	case spec.ActionLambdaCheck:
		plan.Qualifier = step.Qualifier
	case spec.ActionHTTPRequest:
		plan.Method, plan.URL, plan.Headers, plan.Body = step.Method, step.URL, step.Headers, step.Body
		plan.ExpectStatus, plan.ExpectText = step.EffectiveExpectStatus(), step.ExpectText
	case "asg-action":
		if selector := s.t.env.ASG; selector != nil {
			plan.Region, plan.Tags = selector.Region, selector.Tags
		}
		plan.Count = step.Count
		if step.Do == "set" {
			plan.Set = &manifest.GroupSizes{Min: sizeOf(step.Min), Max: sizeOf(step.Max), Desired: sizeOf(step.Desired)}
		}
	}
	return plan
}

// s3Reader returns the plan-side S3 client of account for bucket.
func (s *serviceRun) s3Reader(ctx context.Context, account, bucket string) (S3PlanAPI, string) {
	api, _, problem := s.s3ReaderIn(ctx, account, bucket)
	return api, problem
}

// s3ReaderIn is s3Reader that also says the bucket's region.
func (s *serviceRun) s3ReaderIn(ctx context.Context, account, bucket string) (api S3PlanAPI, region, problem string) {
	region = s.r.x.d.BucketRegion(ctx, bucket)
	if region == "" {
		return nil, "", "could not find the region of bucket " + bucket
	}
	clients, err := s.r.clientsForAccount(ctx, account, region)
	if err != nil {
		return nil, region, ErrorDetail("sign-in", err)
	}
	api, ok := clients.PlanS3()
	if !ok {
		return nil, region, "the S3 client cannot list or head objects"
	}
	return api, region, ""
}

func (s *serviceRun) planGet(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	name := checkSourceReadable + " " + step.Name
	location, _ := spec.ParseS3Location(step.From)
	api, problem := s.s3Reader(ctx, plan.FromAccount, location.Bucket)
	if api == nil {
		plan.Unreadable = true
		s.add(&s.sources, name, "failed", problem)
		return
	}
	prefix := location.Key == "" || strings.HasSuffix(location.Key, "/")
	if !prefix {
		object, found, err := s.headObject(ctx, api, location)
		switch {
		case err != nil:
			plan.Unreadable = true
			s.add(&s.sources, name, "failed", ErrorDetail("s3:HeadObject", err))
		case !found:
			plan.Unreadable = true
			s.add(&s.sources, name, "failed", step.From+" does not exist")
		default:
			plan.Source = &manifest.PinnedSource{Count: 1, TotalSize: object.Size, Objects: []manifest.PinnedObject{object}}
			s.add(&s.sources, name, "passed", fmt.Sprintf("%d bytes, ETag %s, read with account %s", object.Size, object.ETag, plan.FromAccount))
		}
		return
	}
	objects, err := s.listObjects(ctx, api, location)
	if err != nil {
		plan.Unreadable = true
		s.add(&s.sources, name, "failed", err.Error())
		return
	}
	plan.Source = PinPrefix(objects)
	s.add(&s.sources, name, "passed", fmt.Sprintf("%d objects, %d bytes under %s, read with account %s", plan.Source.Count, plan.Source.TotalSize, step.From, plan.FromAccount))
}

// planCheckout resolves the ref of a git-checkout step to a commit, through the
// GitHub connection of the repository's owner, and pins repo, ref and commit:
// the run checks out exactly that commit, so a branch that moves after the plan
// cannot change what is built.
func (s *serviceRun) planCheckout(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	name := checkSourceReadable + " " + step.Name
	fail := func(detail string) {
		plan.Unreadable = true
		s.add(&s.sources, name, "failed", detail)
	}
	owner, _, _ := strings.Cut(step.Repo, "/")
	source, err := s.r.sourceFor(ctx, owner)
	if err != nil {
		fail(fmt.Sprintf("no GitHub connection for owner %q: add one in Admin, GitHub", strings.ToLower(owner)))
		return
	}
	resolver, ok := source.(RefResolver)
	if !ok {
		fail("this runner's GitHub access cannot resolve a branch or tag")
		return
	}
	var commit string
	err = s.call(ctx, "github:ResolveRef", step.Repo+"@"+step.Ref, func(ctx context.Context) (callErr error) {
		commit, callErr = resolver.ResolveRef(ctx, step.Repo, step.Ref)
		return callErr
	})
	var limited *github.RateLimitError
	switch {
	case errors.Is(err, github.ErrRefNotFound) && step.FallbackRef != "" && step.FallbackRef != step.Ref:
		// The job named a ref to use instead. Only a ref that is missing falls back: a repository that
		// cannot be read, or a GitHub that does not answer, still fails the plan.
		missing := step.Ref
		err = s.call(ctx, "github:ResolveRef", step.Repo+"@"+step.FallbackRef, func(ctx context.Context) (callErr error) {
			commit, callErr = resolver.ResolveRef(ctx, step.Repo, step.FallbackRef)
			return callErr
		})
		switch {
		case errors.Is(err, github.ErrRefNotFound):
			fail(fmt.Sprintf("branch or tag %q not found in %s, and neither was fallback_ref %q", missing, step.Repo, step.FallbackRef))
		case errors.As(err, &limited):
			fail("GitHub rate limit reached; plan again later")
		case err != nil:
			fail(fmt.Sprintf("could not resolve %s in %s: %s", step.FallbackRef, step.Repo, githubDetail(err)))
		default:
			plan.Ref, plan.Commit = step.FallbackRef, commit
			s.add(&s.sources, name, "passed", fmt.Sprintf("%s@%s → %s (branch or tag %q not found, so fallback_ref %q is used)",
				step.Repo, step.FallbackRef, shortCommit(commit), missing, step.FallbackRef))
		}
	case errors.Is(err, github.ErrRefNotFound):
		fail(fmt.Sprintf("branch or tag %q not found in %s", step.Ref, step.Repo))
	case errors.Is(err, github.ErrNotFound):
		fail(fmt.Sprintf("repository %s not found, or the GitHub connection of %s cannot read it", step.Repo, strings.ToLower(owner)))
	case errors.As(err, &limited):
		fail("GitHub rate limit reached; plan again later")
	case err != nil:
		fail(fmt.Sprintf("could not resolve %s in %s: %s", step.Ref, step.Repo, githubDetail(err)))
	default:
		plan.Commit = commit
		s.add(&s.sources, name, "passed", fmt.Sprintf("%s@%s → %s", step.Repo, step.Ref, shortCommit(commit)))
	}
}

// shortCommit is the first 12 characters of a commit id, as a plan shows it.
func shortCommit(commit string) string {
	if len(commit) > 12 {
		return commit[:12]
	}
	return commit
}

// planWorkflow checks, through the GitHub connection of the repository's
// owner, that the workflow exists in the repository at the ref (the default
// branch when the step names none, which the plan then pins), that it has the
// workflow_dispatch trigger, and that the connection may start workflows
// there. All three are plan problems: none is left to fail at run time.
func (s *serviceRun) planWorkflow(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	name := checkSourceReadable + " " + step.Name
	fail := func(detail string) {
		plan.Unreadable = true
		s.add(&s.sources, name, "failed", detail)
	}
	owner, _, _ := strings.Cut(step.Repo, "/")
	source, err := s.r.sourceFor(ctx, owner)
	if err != nil {
		fail(fmt.Sprintf("no GitHub connection for owner %q: add one in Admin, GitHub", strings.ToLower(owner)))
		return
	}
	planner, ok := source.(WorkflowPlanner)
	if !ok {
		fail("this runner's GitHub access cannot check a workflow")
		return
	}
	failure := func(err error, what string) {
		var limited *github.RateLimitError
		if errors.As(err, &limited) {
			fail("GitHub rate limit reached; plan again later")
		} else {
			fail(fmt.Sprintf("could not %s: %s", what, githubDetail(err)))
		}
	}
	ref := step.Ref
	if ref == "" {
		err = s.call(ctx, "github:DefaultBranch", step.Repo, func(ctx context.Context) (callErr error) {
			ref, callErr = planner.DefaultBranch(ctx, step.Repo)
			return callErr
		})
		switch {
		case errors.Is(err, github.ErrNotFound):
			fail(fmt.Sprintf("repository %s not found, or the GitHub connection of %s cannot read it", step.Repo, strings.ToLower(owner)))
			return
		case err != nil:
			failure(err, "read the default branch of "+step.Repo)
			return
		}
		plan.Ref = ref
	}
	var content []byte
	err = s.call(ctx, "github:ReadWorkflowFile", step.Repo+"@"+ref+":"+step.Workflow, func(ctx context.Context) (callErr error) {
		content, callErr = planner.ReadWorkflowFile(ctx, step.Repo, ref, step.Workflow)
		return callErr
	})
	switch {
	case errors.Is(err, github.ErrNotFound):
		fail(fmt.Sprintf("workflow %s was not found in %s at %s, or the GitHub connection of %s cannot read the repository", step.Workflow, step.Repo, ref, strings.ToLower(owner)))
		return
	case err != nil:
		failure(err, fmt.Sprintf("read %s in %s", step.Workflow, step.Repo))
		return
	}
	dispatchable, err := github.WorkflowCanBeStartedByHand(content)
	switch {
	case err != nil:
		fail(fmt.Sprintf("workflow %s in %s could not be read as YAML", step.Workflow, step.Repo))
		return
	case !dispatchable:
		fail(fmt.Sprintf("workflow %s in %s cannot be started by hand: add the workflow_dispatch trigger", step.Workflow, step.Repo))
		return
	}
	var allowed bool
	err = s.call(ctx, "github:CanStartWorkflows", step.Repo+":"+step.Workflow, func(ctx context.Context) (callErr error) {
		allowed, callErr = planner.CanStartWorkflows(ctx, step.Repo, step.Workflow)
		return callErr
	})
	switch {
	case errors.Is(err, github.ErrProbeStartedRun):
		fail(fmt.Sprintf("asking GitHub whether the connection may start workflows in %s started a run of %s: GitHub accepted a branch that cannot exist; look at the workflow's runs and stop it", step.Repo, step.Workflow))
	case err != nil:
		failure(err, "check that the GitHub connection can start workflows in "+step.Repo)
	case !allowed:
		fail(fmt.Sprintf("the GitHub connection cannot start workflows in %s: give it Actions read and write", step.Repo))
	default:
		s.add(&s.sources, name, "passed", fmt.Sprintf("%s %s at %s can be started by hand", step.Repo, step.Workflow, ref))
	}
}

// PinPrefix pins a listing: the count, the total size, a hash of the sorted
// key and ETag list and, for a short listing, the objects themselves.
func PinPrefix(objects []manifest.PinnedObject) *manifest.PinnedSource {
	pinned := &manifest.PinnedSource{Prefix: true, Count: len(objects)}
	hash := sha256.New()
	for _, object := range objects {
		pinned.TotalSize += object.Size
		_, _ = fmt.Fprintf(hash, "%s\t%s\t%s\n", object.Key, object.ETag, object.VersionID)
	}
	pinned.ListHash = hex.EncodeToString(hash.Sum(nil))
	if len(objects) <= manifest.MaxPinnedObjects {
		pinned.Objects = objects
	}
	return pinned
}

// PinMatched pins the objects a delete would remove: count, total size, a hash
// of the sorted keys and, for a short list, the keys themselves. The plan and
// the delete executor both use it, so the two hashes are comparable.
func PinMatched(objects []manifest.PinnedObject) *manifest.Matched {
	keys := make([]string, len(objects))
	matched := &manifest.Matched{Count: len(objects)}
	for i, object := range objects {
		keys[i] = object.Key
		matched.TotalSize += object.Size
	}
	sort.Strings(keys)
	matched.KeysHash = HashKeys(keys)
	if len(keys) <= manifest.MaxPinnedObjects {
		matched.Keys = keys
	}
	return matched
}

// HashKeys is the hash of a sorted key list that Matched.KeysHash holds.
func HashKeys(sortedKeys []string) string {
	hash := sha256.New()
	for _, key := range sortedKeys {
		_, _ = fmt.Fprintf(hash, "%s\n", key)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func (s *serviceRun) headObject(ctx context.Context, api S3PlanAPI, location spec.S3Location) (object manifest.PinnedObject, found bool, err error) {
	found = true
	err = s.call(ctx, "s3:HeadObject", "s3://"+location.Bucket+"/"+location.Key, func(ctx context.Context) error {
		out, callErr := api.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(location.Bucket), Key: aws.String(location.Key)})
		if isMissing(callErr) {
			found = false
			return nil
		}
		if callErr != nil {
			return callErr
		}
		object = manifest.PinnedObject{
			Key: location.Key, ETag: aws.ToString(out.ETag), VersionID: aws.ToString(out.VersionId), Size: aws.ToInt64(out.ContentLength),
		}
		return nil
	})
	return object, found, err
}

// listObjects lists every object under the prefix, sorted by key, as one logged call.
func (s *serviceRun) listObjects(ctx context.Context, api S3PlanAPI, location spec.S3Location) ([]manifest.PinnedObject, error) {
	var objects []manifest.PinnedObject
	err := s.call(ctx, "s3:ListObjectsV2", "s3://"+location.Bucket+"/"+location.Key, func(ctx context.Context) (callErr error) {
		objects, callErr = ListPrefix(ctx, api, location.Bucket, location.Key)
		return callErr
	})
	if errors.Is(err, ErrTooManyObjects) {
		return nil, fmt.Errorf("more than %d objects under s3://%s/%s", MaxListedObjects, location.Bucket, location.Key)
	}
	if err != nil {
		return nil, fmt.Errorf("%s", ErrorDetail("s3:ListObjectsV2", err))
	}
	return objects, nil
}

// ErrTooManyObjects says a listing is longer than MaxListedObjects.
var ErrTooManyObjects = errors.New("too many objects")

// ListPrefix lists every object under a prefix, sorted by key. More than
// MaxListedObjects gives ErrTooManyObjects: nothing here pretends to know a
// huge listing. The plan and the executors both use it, so what is pinned and
// what is checked are listed the same way.
func ListPrefix(ctx context.Context, api S3Lister, bucket, prefix string) ([]manifest.PinnedObject, error) {
	var objects []manifest.PinnedObject
	var token *string
	for {
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		page, err := api.ListObjectsV2(callCtx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix), ContinuationToken: token})
		cancel()
		if err != nil {
			return nil, err
		}
		for _, item := range page.Contents {
			objects = append(objects, manifest.PinnedObject{Key: aws.ToString(item.Key), ETag: aws.ToString(item.ETag), Size: aws.ToInt64(item.Size)})
		}
		if len(objects) > MaxListedObjects {
			return nil, ErrTooManyObjects
		}
		if !aws.ToBool(page.IsTruncated) || page.NextContinuationToken == nil {
			break
		}
		token = page.NextContinuationToken
	}
	sort.Slice(objects, func(i, j int) bool { return objects[i].Key < objects[j].Key })
	return objects, nil
}

// bucketCheckDetail describes a failed HeadBucket of the bucket the step names
// for account. Every request of a connected account's client carries that
// account as the expected bucket owner, so a 403 means the bucket is owned by
// another account or that account's role cannot reach it: either way it is a
// definite refusal, never a state to retry or to treat as unknown.
func bucketCheckDetail(err error, bucket, account string) string {
	var api smithy.APIError
	var response *awshttp.ResponseError
	denied := (errors.As(err, &api) && (api.ErrorCode() == "Forbidden" || api.ErrorCode() == "AccessDenied")) ||
		(errors.As(err, &response) && response.HTTPStatusCode() == http.StatusForbidden)
	if !denied {
		return ErrorDetail("s3:HeadBucket", err)
	}
	return fmt.Sprintf("bucket %s is not owned by account %s, or cannot be reached with that account's role (%s)", bucket, account, ErrorDetail("s3:HeadBucket", err))
}

func (s *serviceRun) planDestination(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	name := checkDestinationReachable + " " + step.Name
	location, _ := spec.ParseS3Location(step.To)
	api, problem := s.s3Reader(ctx, plan.ToAccount, location.Bucket)
	if api == nil {
		plan.Unreadable = true
		s.add(&s.dest, name, "failed", problem)
		return
	}
	err := s.call(ctx, "s3:HeadBucket", location.Bucket, func(ctx context.Context) error {
		_, callErr := api.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(location.Bucket)})
		return callErr
	})
	if err != nil {
		plan.Unreadable = true
		s.add(&s.dest, name, "failed", bucketCheckDetail(err, location.Bucket, plan.ToAccount))
		return
	}
	s.add(&s.dest, name, "passed", fmt.Sprintf("bucket %s answers to account %s", location.Bucket, plan.ToAccount))
}

// planPublish checks the destination like a put does, and also lists the live
// prefix to show its count and size in the check. They are not pinned in the
// manifest, whose identity covers the steps: a live prefix that another run
// changed meanwhile must not void the approval, because a publish works out
// its own changes when it runs, from the folder the build makes.
func (s *serviceRun) planPublish(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	name := checkDestinationReachable + " " + step.Name
	location, _ := spec.ParseS3Location(step.To)
	api, problem := s.s3Reader(ctx, plan.ToAccount, location.Bucket)
	if api == nil {
		plan.Unreadable = true
		s.add(&s.dest, name, "failed", problem)
		return
	}
	err := s.call(ctx, "s3:HeadBucket", location.Bucket, func(ctx context.Context) error {
		_, callErr := api.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(location.Bucket)})
		return callErr
	})
	if err != nil {
		plan.Unreadable = true
		s.add(&s.dest, name, "failed", bucketCheckDetail(err, location.Bucket, plan.ToAccount))
		return
	}
	live, err := s.listObjects(ctx, api, location)
	if err != nil {
		plan.Unreadable = true
		s.add(&s.dest, name, "failed", err.Error())
		return
	}
	var size int64
	for _, object := range live {
		size += object.Size
	}
	s.add(&s.dest, name, "passed", fmt.Sprintf("bucket %s answers to account %s; %s holds %d objects (%d bytes) now. The files to change are known after the build, when the step runs",
		location.Bucket, plan.ToAccount, step.To, len(live), size))
}

// cloudFrontRegion is where the CloudFront API is signed.
const cloudFrontRegion = "us-east-1"

// planInvalidation checks, with the credential of the account in each
// distribution's ARN, that the distribution exists. A failure of one does not
// stop the check of the others.
func (s *serviceRun) planInvalidation(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	distributions := step.InvalidationDistributions()
	for _, distribution := range distributions {
		name := checkDistributionExists + " " + step.Name
		if len(step.Distributions) > 0 {
			id, _ := spec.DistributionID(distribution)
			name += " " + id
		}
		s.checkInvalidationDistribution(ctx, name, distribution, plan)
	}
}

func (s *serviceRun) checkInvalidationDistribution(ctx context.Context, name, distribution string, plan *manifest.StepPlan) {
	account, _ := spec.DistributionAccount(distribution)
	id, _ := spec.DistributionID(distribution)
	clients, err := s.r.clientsForAccount(ctx, account, cloudFrontRegion)
	if err != nil {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", ErrorDetail("sign-in", err))
		return
	}
	if clients.CloudFront == nil {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", "the CloudFront client is not available")
		return
	}
	var status string
	err = s.call(ctx, "cloudfront:GetDistribution", id, func(ctx context.Context) error {
		out, callErr := clients.CloudFront.GetDistribution(ctx, &cloudfront.GetDistributionInput{Id: aws.String(id)})
		if callErr == nil && out.Distribution != nil {
			status = aws.ToString(out.Distribution.Status)
		}
		return callErr
	})
	if err != nil {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", ErrorDetail("cloudfront:GetDistribution", err))
		return
	}
	s.add(&s.core, name, "passed", fmt.Sprintf("distribution %s exists in account %s (%s); it will be asked to invalidate %s", id, account, status, strings.Join(plan.Paths, ", ")))
}

func (s *serviceRun) planDelete(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	name := checkTargetListed + " " + step.Name
	location, _ := spec.ParseS3Location(step.Target)
	api, problem := s.s3Reader(ctx, plan.Account, location.Bucket)
	if api == nil {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", problem)
		return
	}
	var matched []manifest.PinnedObject
	if strings.HasSuffix(location.Key, "/") {
		var err error
		if matched, err = s.listObjects(ctx, api, location); err != nil {
			plan.Unreadable = true
			s.add(&s.core, name, "failed", err.Error())
			return
		}
	} else { // one exact key: never a longer key that merely starts with it
		object, found, err := s.headObject(ctx, api, location)
		if err != nil {
			plan.Unreadable = true
			s.add(&s.core, name, "failed", ErrorDetail("s3:HeadObject", err))
			return
		}
		if found {
			matched = append(matched, object)
		}
	}
	plan.Matched = PinMatched(matched)
	total := plan.Matched.TotalSize
	if limit := step.EffectiveMaxObjects(); len(matched) > limit {
		s.add(&s.core, name, "failed", fmt.Sprintf("%d objects match %s, more than max_objects %d: nothing would be deleted", len(matched), step.Target, limit))
		return
	}
	s.add(&s.core, name, "passed", fmt.Sprintf("%d objects, %d bytes would be deleted from %s with account %s", len(matched), total, step.Target, plan.Account))
}

// checkBranchVersionExists checks, through the GitHub connection of the
// owner, that the chosen version is a branch of the repository named by a
// github:// versions.from.
func (s *serviceRun) checkBranchVersionExists(ctx context.Context, repo string) {
	owner, _, _ := strings.Cut(repo, "/")
	source, err := s.r.sourceFor(ctx, owner)
	if err != nil {
		s.add(&s.core, checkVersionExists, "failed", fmt.Sprintf("no GitHub connection for owner %q: add one in Admin, GitHub", strings.ToLower(owner)))
		return
	}
	var exists bool
	if err := s.call(ctx, "github:BranchExists", repo+"@"+s.t.version, func(ctx context.Context) (callErr error) {
		exists, callErr = source.BranchExists(ctx, repo, s.t.version)
		return callErr
	}); err != nil {
		s.add(&s.core, checkVersionExists, "failed", "could not look up branch "+s.t.version+": "+githubDetail(err))
		return
	}
	if !exists {
		s.add(&s.core, checkVersionExists, "failed", fmt.Sprintf("branch %s does not exist in %s", s.t.version, repo))
		return
	}
	s.add(&s.core, checkVersionExists, "passed", fmt.Sprintf("branch %s exists in %s", s.t.version, repo))
}

// checkVersionExists looks, with the account of versions.from, for the object
// (or, when the template ends at the version folder, for any object under it)
// that makes the chosen version one the service's list would offer.
func (s *serviceRun) checkVersionExists(ctx context.Context) {
	if repo, ok := s.t.versions.GitHubRepo(); ok {
		s.checkBranchVersionExists(ctx, repo)
		return
	}
	filled, err := spec.Substitute(s.t.versions.From, map[string]string{"service": s.t.name, "version": s.t.version})
	location, parseErr := spec.ParseS3Location(filled)
	if err != nil || parseErr != nil {
		s.add(&s.core, checkVersionExists, "failed", "versions.from does not give a location for version "+s.t.version)
		return
	}
	account := s.t.versions.Account
	if account == "" {
		account = s.r.run.AWSAccount
	}
	api, problem := s.s3Reader(ctx, account, location.Bucket)
	if api == nil {
		s.add(&s.core, checkVersionExists, "failed", problem)
		return
	}
	var found bool
	target := "s3://" + location.Bucket + "/" + location.Key
	if folder := strings.HasSuffix(s.t.versions.From, "{version}") || strings.HasSuffix(s.t.versions.From, "{version}/"); folder {
		// The version folder alone is the version.
		location.Key = strings.TrimSuffix(location.Key, "/") + "/"
		target = "s3://" + location.Bucket + "/" + location.Key
		var objects []manifest.PinnedObject
		err = s.call(ctx, "s3:ListObjectsV2", target, func(ctx context.Context) (callErr error) {
			objects, callErr = ListPrefix(ctx, api, location.Bucket, location.Key)
			return callErr
		})
		found = len(objects) > 0
	} else {
		_, found, err = s.headObject(ctx, api, location)
	}
	switch {
	case err != nil && !errors.Is(err, ErrTooManyObjects):
		s.add(&s.core, checkVersionExists, "failed", ErrorDetail("s3", err))
	case !found && !errors.Is(err, ErrTooManyObjects):
		s.add(&s.core, checkVersionExists, "failed", target+" does not exist")
	default:
		s.add(&s.core, checkVersionExists, "passed", target+" exists, read with account "+account)
	}
}

// planPhase is the phase a step's plan entry records: "" for an ordinary step,
// else the block the step belongs to (on_failure, on_success or always).
func planPhase(step spec.Step) string {
	if phase := step.Phase(); phase != spec.PhaseRun {
		return phase
	}
	return ""
}
