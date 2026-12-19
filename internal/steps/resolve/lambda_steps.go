package resolve

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/rcss-labs/yumdrake/internal/lambdametrics"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// The plans of lambda-alias, lambda-shift and lambda-check. Each fills
// plan.Lambda (a block with function:) or plan.Lambdas (functions:), one
// entry per function the step acts on (spec.Step.LambdaTargets), and adds its
// checks with the step's name; on a several-function service each check name
// ends with " <function>".

// Check names of the new steps, each followed by " <step name>" (and " <function>").
const (
	checkTargetVersion   = "target version exists"
	checkTargetAlias     = "target alias exists"
	checkAliasOneVersion = "alias on one version"
	checkTargetStep      = "target version"
	checkAlarmsExist     = "alarms exist"
)

// describeAlarmsBatch is the most alarm names DescribeAlarms takes in one call.
const describeAlarmsBatch = 100

// lambdaStepRun is what the plan of one Lambda step shares between its functions.
type lambdaStepRun struct {
	step  spec.Step
	plan  *manifest.StepPlan
	multi bool
	api   LambdaAPI
	// names are the functions the step acts on, in block order; lambdas their plans.
	names   []string
	lambdas []manifest.PlannedLambda
}

// checkName is name for step (and function, on a service with several functions).
func (r *lambdaStepRun) checkName(name, function string) string {
	name += " " + r.step.Name
	if r.multi {
		name += " " + function
	}
	return name
}

// fail adds a failed check and marks the plan unreadable.
func (s *serviceRun) failLambda(r *lambdaStepRun, name, function, detail string) {
	r.plan.Unreadable = true
	s.add(&s.core, r.checkName(name, function), "failed", detail)
}

// startLambdaStep resolves the functions of the step and the Lambda client;
// ok is false after a failed check has been added.
func (s *serviceRun) startLambdaStep(ctx context.Context, step spec.Step, plan *manifest.StepPlan) (*lambdaStepRun, bool) {
	block := s.t.env.Lambda
	r := &lambdaStepRun{step: step, plan: plan}
	name := checkFunctionExists + " " + step.Name
	if block == nil {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", "this service has no lambda block")
		return nil, false
	}
	r.multi = block.Multi()
	functions, missing := step.LambdaTargets(*block)
	if len(missing) > 0 {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", fmt.Sprintf("the step names %s, which the lambda block of this service does not have (it has %s)",
			quoteAll(missing), quoteAll(block.Names())))
		return nil, false
	}
	api, ok := s.lambdaClient(ctx, plan, name)
	if !ok {
		return nil, false
	}
	r.api, r.names = api, functions
	for _, function := range functions {
		r.lambdas = append(r.lambdas, manifest.PlannedLambda{Function: function, Region: block.Region, Alias: step.Alias})
	}
	return r, true
}

func quoteAll(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = fmt.Sprintf("%q", name)
	}
	return strings.Join(quoted, ", ")
}

// finish puts the per-function plans where the plan's shape wants them.
func (r *lambdaStepRun) finish() {
	if r.multi {
		r.plan.Lambdas = r.lambdas
		return
	}
	if len(r.lambdas) > 0 {
		r.plan.Lambda = &r.lambdas[0]
	}
}

// functionExists reads the function as lambda-invoke does (a function being
// updated still plans: these steps only read it, or move its alias).
func (s *serviceRun) functionExists(ctx context.Context, r *lambdaStepRun, function string) bool {
	region := s.t.env.Lambda.Region
	config, err := s.getFunction(ctx, r.api, function, "")
	switch {
	case IsLambdaNotFound(err):
		s.failLambda(r, checkFunctionExists, function, fmt.Sprintf("function %q does not exist in %s", function, region))
		return false
	case err != nil:
		s.failLambda(r, checkFunctionExists, function, LambdaErrorDetail("lambda:GetFunction", err))
		return false
	}
	s.add(&s.core, r.checkName(checkFunctionExists, function), "passed", fmt.Sprintf("function %s in %s: %s, state %s, last update %s",
		function, region, packageTypeOf(config), orUnknown(string(config.State)), orUnknown(string(config.LastUpdateStatus))))
	return true
}

// readAlias reads an alias as one logged call.
func (s *serviceRun) readAlias(ctx context.Context, api LambdaAPI, function, alias string) (*lambda.GetAliasOutput, error) {
	var out *lambda.GetAliasOutput
	err := s.call(ctx, "lambda:GetAlias", function+":"+alias, func(ctx context.Context) (callErr error) {
		out, callErr = api.GetAlias(ctx, &lambda.GetAliasInput{FunctionName: aws.String(function), Name: aws.String(alias)})
		return callErr
	})
	return out, err
}

// weightsOf are the additional version weights of an alias, nil when it has none.
func weightsOf(alias *lambda.GetAliasOutput) map[string]float64 {
	if !splitsTraffic(alias) {
		return nil
	}
	weights := make(map[string]float64, len(alias.RoutingConfig.AdditionalVersionWeights))
	for version, weight := range alias.RoutingConfig.AdditionalVersionWeights {
		weights[version] = weight
	}
	return weights
}

// weightsText is "10% on 8, 5% on 9", ordered by version.
func weightsText(weights map[string]float64) string {
	versions := make([]string, 0, len(weights))
	for version := range weights {
		versions = append(versions, version)
	}
	sort.Strings(versions)
	parts := make([]string, len(versions))
	for i, version := range versions {
		parts[i] = fmt.Sprintf("%g%% on %s", weights[version]*100, version)
	}
	return strings.Join(parts, ", ")
}

// readStepAlias reads the alias the step moves and pins its version and
// weights; oneVersion refuses a split alias (lambda-shift).
func (s *serviceRun) readStepAlias(ctx context.Context, r *lambdaStepRun, i int, oneVersion bool) bool {
	fn := &r.lambdas[i]
	out, err := s.readAlias(ctx, r.api, fn.Function, r.step.Alias)
	switch {
	case IsLambdaNotFound(err):
		s.failLambda(r, checkAliasExists, fn.Function, fmt.Sprintf("alias %q does not exist on function %q: create it first, Yumdrake does not create aliases", r.step.Alias, fn.Function))
		return false
	case err != nil:
		s.failLambda(r, checkAliasExists, fn.Function, LambdaErrorDetail("lambda:GetAlias", err))
		return false
	}
	fn.AliasVersion, fn.AliasWeights = aws.ToString(out.FunctionVersion), weightsOf(out)
	s.add(&s.core, r.checkName(checkAliasExists, fn.Function), "passed", fmt.Sprintf("alias %s points at version %s", r.step.Alias, fn.AliasVersion))
	if oneVersion {
		if fn.AliasWeights != nil {
			s.failLambda(r, checkAliasOneVersion, fn.Function, fmt.Sprintf(
				"alias %q of function %q splits traffic (%s): use lambda-alias to reset it first", r.step.Alias, fn.Function, weightsText(fn.AliasWeights)))
			return false
		}
		s.add(&s.core, r.checkName(checkAliasOneVersion, fn.Function), "passed", fmt.Sprintf("alias %s sends all traffic to version %s", r.step.Alias, fn.AliasVersion))
	}
	return true
}

// resolveTarget pins the version the step moves the alias to.
func (s *serviceRun) resolveTarget(ctx context.Context, r *lambdaStepRun, i int) bool {
	fn, to := &r.lambdas[i], r.step.Lambda.To
	switch {
	case to == nil:
		s.failLambda(r, checkTargetVersion, fn.Function, "the step has no to:")
		return false
	case to.Version != "":
		if _, err := s.getFunction(ctx, r.api, fn.Function, to.Version); err != nil {
			detail := LambdaErrorDetail("lambda:GetFunction", err)
			if IsLambdaNotFound(err) {
				detail = fmt.Sprintf("version %q does not exist on function %q", to.Version, fn.Function)
			}
			s.failLambda(r, checkTargetVersion, fn.Function, detail)
			return false
		}
		fn.TargetVersion = to.Version
		s.add(&s.core, r.checkName(checkTargetVersion, fn.Function), "passed", fmt.Sprintf("version %s of %s exists", to.Version, fn.Function))
	case to.Alias != "":
		out, err := s.readAlias(ctx, r.api, fn.Function, to.Alias)
		switch {
		case IsLambdaNotFound(err):
			s.failLambda(r, checkTargetAlias, fn.Function, fmt.Sprintf("alias %q does not exist on function %q", to.Alias, fn.Function))
			return false
		case err != nil:
			s.failLambda(r, checkTargetAlias, fn.Function, LambdaErrorDetail("lambda:GetAlias", err))
			return false
		case splitsTraffic(out):
			s.failLambda(r, checkTargetAlias, fn.Function, fmt.Sprintf("alias %q of function %q splits traffic: it points at no one version to copy", to.Alias, fn.Function))
			return false
		}
		fn.TargetAlias, fn.TargetVersion = to.Alias, aws.ToString(out.FunctionVersion)
		s.add(&s.core, r.checkName(checkTargetAlias, fn.Function), "passed", fmt.Sprintf("alias %s points at version %s", to.Alias, fn.TargetVersion))
	case to.Step != "":
		fn.TargetStep = to.Step
		s.add(&s.core, r.checkName(checkTargetStep, fn.Function), "not_verified",
			fmt.Sprintf("the version is the one step %s publishes in this run, read when the step runs", to.Step))
	}
	return true
}

// settleRestore sets InPlace and Restorable from what the plan pinned, and says what a restore does.
func (s *serviceRun) settleRestore(r *lambdaStepRun, i int) {
	fn := &r.lambdas[i]
	fn.InPlace = fn.TargetVersion != "" && fn.AliasVersion == fn.TargetVersion && fn.AliasWeights == nil
	fn.Restorable = !fn.InPlace
	name := r.checkName(checkRestorePossible, fn.Function)
	if fn.InPlace {
		s.add(&s.core, name, "not_verified", fmt.Sprintf("alias %s already points at version %s: the step changes nothing, so there is nothing to restore", fn.Alias, fn.AliasVersion))
		return
	}
	text := fmt.Sprintf("Restore points alias %s back at version %s", fn.Alias, fn.AliasVersion)
	if fn.AliasWeights != nil {
		text += " (with weights " + weightsText(fn.AliasWeights) + ")"
	}
	s.add(&s.core, name, "passed", text)
}

// planLambdaAlias checks a lambda-alias step: the alias exists on every
// function, the target version exists (to: version) or the target alias
// points at one version (to: alias), and pins AliasVersion, AliasWeights,
// TargetVersion and InPlace.
func (s *serviceRun) planLambdaAlias(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	r, ok := s.startLambdaStep(ctx, step, plan)
	if !ok {
		return
	}
	defer r.finish()
	for i, function := range r.names {
		if s.functionExists(ctx, r, function) && s.readStepAlias(ctx, r, i, false) && s.resolveTarget(ctx, r, i) {
			s.settleRestore(r, i)
		}
	}
}

// planLambdaShift checks a lambda-shift step: the alias exists on every
// function and points at one version, the target resolves as for
// lambda-alias (to: step is noted, not read), and the check's alarms exist.
func (s *serviceRun) planLambdaShift(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	r, ok := s.startLambdaStep(ctx, step, plan)
	if !ok {
		return
	}
	defer r.finish()
	for i, function := range r.names {
		if s.functionExists(ctx, r, function) && s.readStepAlias(ctx, r, i, true) && s.resolveTarget(ctx, r, i) {
			s.settleRestore(r, i)
		}
	}
	if step.Lambda != nil && step.Lambda.Check != nil {
		s.checkAlarmsExist(ctx, r, step.Lambda.Check.Alarms)
	}
}

// planLambdaCheck checks a lambda-check step: every function (and the
// qualifier, when the step names one) exists and the alarms exist.
func (s *serviceRun) planLambdaCheck(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	r, ok := s.startLambdaStep(ctx, step, plan)
	if !ok {
		return
	}
	defer r.finish()
	plan.Qualifier = step.Qualifier
	for i, function := range r.names {
		r.lambdas[i].Qualifier = step.Qualifier
		if !s.functionExists(ctx, r, function) || step.Qualifier == "" {
			continue
		}
		if _, err := s.getFunction(ctx, r.api, function, step.Qualifier); err != nil {
			detail := LambdaErrorDetail("lambda:GetFunction", err)
			if IsLambdaNotFound(err) {
				detail = fmt.Sprintf("qualifier %q does not exist on function %q", step.Qualifier, function)
			}
			s.failLambda(r, checkQualifierExists, function, detail)
			continue
		}
		s.add(&s.core, r.checkName(checkQualifierExists, function), "passed", fmt.Sprintf("%s:%s exists", function, step.Qualifier))
	}
	if step.Lambda != nil && step.Lambda.Check != nil {
		s.checkAlarmsExist(ctx, r, step.Lambda.Check.Alarms)
	}
}

// checkAlarmsExist reads the alarms once, in the block's region, and adds the
// "alarms exist" check of every function of the step.
func (s *serviceRun) checkAlarmsExist(ctx context.Context, r *lambdaStepRun, alarms []string) {
	if len(alarms) == 0 {
		return
	}
	missing, problem := s.missingAlarms(ctx, s.t.env.Lambda.Region, alarms)
	for _, function := range r.names {
		switch {
		case problem != "":
			s.failLambda(r, checkAlarmsExist, function, problem)
		case len(missing) > 0:
			s.failLambda(r, checkAlarmsExist, function, fmt.Sprintf("CloudWatch alarm %s does not exist in %s", quoteAll(missing), s.t.env.Lambda.Region))
		default:
			s.add(&s.core, r.checkName(checkAlarmsExist, function), "passed", fmt.Sprintf("alarms %s exist in %s", strings.Join(alarms, ", "), s.t.env.Lambda.Region))
		}
	}
}

// missingAlarms names the alarms (metric or composite) that DescribeAlarms
// does not find in region; problem says why they could not be read.
func (s *serviceRun) missingAlarms(ctx context.Context, region string, names []string) (missing []string, problem string) {
	clients, err := s.r.clientsForAccount(ctx, s.r.run.AWSAccount, region)
	switch {
	case err != nil:
		return nil, ErrorDetail("sign-in", err)
	case clients.CloudWatch == nil:
		return nil, "this runner has no CloudWatch client"
	}
	var api lambdametrics.CloudWatchAPI = clients.CloudWatch
	found := map[string]bool{}
	for batch := range slices.Chunk(names, describeAlarmsBatch) {
		var token *string
		for {
			var out *cloudwatch.DescribeAlarmsOutput
			err := s.call(ctx, "cloudwatch:DescribeAlarms", strings.Join(batch, ","), func(ctx context.Context) (callErr error) {
				out, callErr = api.DescribeAlarms(ctx, &cloudwatch.DescribeAlarmsInput{
					AlarmNames: batch, AlarmTypes: []cwtypes.AlarmType{cwtypes.AlarmTypeMetricAlarm, cwtypes.AlarmTypeCompositeAlarm},
					NextToken: token, MaxRecords: aws.Int32(describeAlarmsBatch),
				})
				return callErr
			})
			if err != nil {
				return nil, LambdaErrorDetail("cloudwatch:DescribeAlarms", err)
			}
			for _, alarm := range out.MetricAlarms {
				found[aws.ToString(alarm.AlarmName)] = true
			}
			for _, alarm := range out.CompositeAlarms {
				found[aws.ToString(alarm.AlarmName)] = true
			}
			if token = out.NextToken; token == nil {
				break
			}
		}
	}
	for _, name := range names {
		if !found[name] {
			missing = append(missing, name)
		}
	}
	return missing, ""
}
