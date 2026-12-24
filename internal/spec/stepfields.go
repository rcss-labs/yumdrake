package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// This file is the single home of the per-action rules of step fields: which
// action takes which field, which fields take placeholders, which actions use
// the workspace and what they read and write there. The parser, ValidateJob,
// the resolver, the executors and the API all ask these functions.

// stepFieldUses maps a field that only some actions take to those actions.
// Fields every action takes (name, use, group, needs, max_parallel, and timeout
// except on copy-config) are not listed.
var stepFieldUses = map[string][]string{
	"stable_for":              {"verify"},
	"count":                   {"ecs-resume", "asg-action"},
	"do":                      {"s3-action", "ec2-action", "asg-action", "rds-action", "events-rule", ActionEKSNodegroup, ActionK8sCronJob},
	"min":                     {"asg-action", "ecs-scale", ActionEKSNodegroup, ActionK8sScale},
	"max":                     {"asg-action", "ecs-scale", "log-check", ActionEKSNodegroup, ActionK8sScale},
	"desired":                 {"asg-action", "ecs-scale", ActionEKSNodegroup},
	"command":                 {"ecs-run-task", "ssm-command"},
	"container":               {"ecs-run-task"},
	"entrypoint":              {"ecs-run-task"},
	"strategy":                {"ecs-deploy"},
	"pattern":                 {"log-check"},
	"watch":                   {"log-check"},
	"from":                    {"s3-action", "s3-publish", "ecr-promote", "lambda-deploy", "approval", ActionTerragruntPlan, ActionTerragruntApply, ActionHelmDiff, ActionHelmUpgrade, ActionK8sJob, ActionK8sApply},
	"required":                {"approval", UseSnykCheck},
	"expires":                 {"approval"},
	"alias":                   {"lambda-deploy", ActionLambdaAlias, ActionLambdaShift},
	"payload":                 {"lambda-invoke"},
	"qualifier":               {"lambda-invoke", ActionLambdaCheck},
	"function":                {"lambda-invoke", ActionLambdaAlias, ActionLambdaShift, ActionLambdaCheck},
	"functions":               {ActionLambdaAlias, ActionLambdaShift, ActionLambdaCheck},
	"steps":                   {ActionLambdaShift},
	"interval":                {ActionLambdaShift},
	"check":                   {ActionLambdaShift},
	"window":                  {ActionLambdaCheck},
	"max_error_rate":          {ActionLambdaCheck},
	"max_throttles":           {ActionLambdaCheck},
	"max_p99_ms":              {ActionLambdaCheck},
	"max_iterator_age_ms":     {ActionLambdaCheck},
	"alarms":                  {ActionLambdaCheck},
	"allow_insufficient_data": {ActionLambdaCheck},
	"min_invocations":         {ActionLambdaCheck},
	"to":                      {"s3-action", "s3-publish", "git-checkout", ActionLambdaAlias, ActionLambdaShift},
	"repo":                    {"git-checkout", "github-workflow", ActionHelmDiff, ActionHelmUpgrade},
	"ref":                     {"git-checkout", "github-workflow"},
	"fallback_ref":            {"git-checkout"},
	"workflow":                {"github-workflow"},
	"inputs":                  {"github-workflow", "run-job"},
	"job":                     {"run-job"},
	"versions":                {"run-job"},
	"from_account":            {"s3-action", "ecr-promote"},
	"from_region":             {"ecr-promote"},
	"tag":                     {"ecr-promote"},
	"to_regions":              {"ecr-promote"},
	"scan":                    {"ecr-promote"},
	"signed_by":               {"ecr-promote"},
	"to_account":              {"s3-action", "s3-publish"},
	"target":                  {"s3-action"},
	"account":                 {"s3-action"},
	"max_objects":             {"s3-action"},
	"run_in":                  slices.Concat([]string{"run-code", ActionTerragruntPlan, ActionTerragruntApply}, HelmActions, K8sActions, EKSActions),
	"image":                   {"run-code", ActionTerragruntPlan, ActionTerragruntApply, UseSnykCheck},
	"code":                    {"run-code"},
	"path":                    {"run-code", ActionTerragruntPlan, ActionTerragruntApply},
	"keep":                    {"run-code"},
	"env":                     {"run-code", "ssm-command"},
	"secrets":                 {"run-code", "http-request"},
	"max_concurrency":         {"ssm-command"},
	"cpu":                     {"run-code", ActionTerragruntPlan, ActionTerragruntApply},
	"memory":                  {"run-code", ActionTerragruntPlan, ActionTerragruntApply},
	"retries_on_interruption": {"run-code"},
	"cache":                   {"run-code"},
	"outputs":                 {"run-code", ActionTerragruntApply},
	"all":                     {ActionTerragruntPlan, ActionTerragruntApply},
	"allow_destroy":           {ActionTerragruntApply, UseTerraDuckTelApply},
	"expect":                  {ActionTerragruntPlan, UseTerraDuckTelPlan, ActionHelmDiff, ActionK8sApply},
	"delete":                  {"s3-publish"},
	"last":                    {"s3-publish"},
	"cache_control":           {"s3-publish"},
	"allow_shrink":            {"s3-publish"},
	"replace_all":             {"s3-publish"},
	"distribution":            {"cf-invalidation", "cf-origin"},
	"distributions":           {"cf-invalidation"},
	"zone":                    {"route53-record"},
	"zone_account":            {"route53-record"},
	"record":                  {"route53-record"},
	"type":                    {"route53-record"},
	"weights":                 {"route53-record"},
	"alias_target":            {"route53-record"},
	"behaviour":               {"cf-origin"},
	"origin":                  {"cf-origin"},
	"paths":                   {"cf-invalidation"},
	"health":                  {"verify"},
	"url":                     {"verify", "http-request"},
	"expect_status":           {"verify", "http-request"},
	"expect_text":             {"verify", "lambda-invoke", "http-request"},
	"method":                  {"http-request"},
	"headers":                 {"http-request"},
	"body":                    {"http-request"},
	"connection":              terraDuckTelUses,
	"workspace":               terraDuckTelUses,
	"branch":                  {UseTerraDuckTelApply, UseTerraDuckTelPlan},
	"variables":               {UseTerraDuckTelApply, UseTerraDuckTelPlan},
	"secret_variables":        {UseTerraDuckTelApply, UseTerraDuckTelPlan},
	"fail_on":                 {UseTerraDuckTelDrift, UseSnykCheck},
	"approve_on":              {UseSnykCheck},
	"wait":                    {UseSnykCheck, ActionK8sCronJob, ActionLambdaCheck},
	"allow_unscanned":         {UseSnykCheck},
	"max_age":                 {UseTerraDuckTelDrift},
	"cluster":                 slices.Concat(HelmActions, K8sActions, EKSActions),
	"namespace":               slices.Concat(HelmActions, K8sActions),
	"release":                 HelmActions,
	"chart":                   {ActionHelmDiff, ActionHelmUpgrade},
	"version":                 {ActionHelmDiff, ActionHelmUpgrade, ActionEKSAddon},
	"nodegroup":               {ActionEKSNodegroup},
	"kubernetes_version":      {ActionEKSNodegroup},
	"release_version":         {ActionEKSNodegroup},
	"addon":                   {ActionEKSAddon},
	"resolve_conflicts":       {ActionEKSAddon},
	"allow_overwrite":         {ActionEKSAddon},
	"values":                  {ActionHelmDiff, ActionHelmUpgrade},
	"set":                     {ActionHelmDiff, ActionHelmUpgrade},
	"revision":                {ActionHelmRollback},
	"manifest":                {ActionK8sJob},
	"from_cronjob":            {ActionK8sJob},
	"workload":                {ActionK8sRestart, ActionK8sScale},
	"workloads":               {ActionK8sWait},
	"replicas":                {ActionK8sScale},
	"condition":               {ActionK8sWait},
	"selector":                {ActionK8sShutdown, ActionK8sResume},
	"manifests":               {ActionK8sApply},
	"kustomize":               {ActionK8sApply},
	"allow_prune":             {ActionK8sApply},
	"cronjob":                 {ActionK8sCronJob},
	"channel":                 {"slack-message"},
	"text":                    {"slack-message"},
	"approve":                 append(slices.Concat(ApproveSteps, OptionalApproveSteps), UseSnykCheck),
}

// s3ActionFieldDo maps an s3-action field to the do values that take it.
var s3ActionFieldDo = map[string][]string{
	"from":         {"get", "put"},
	"to":           {"get", "put"},
	"from_account": {"get"},
	"to_account":   {"put"},
	"target":       {"delete"},
	"account":      {"delete"},
	"max_objects":  {"delete"},
}

// actionDo lists the do values of each action that has a do field.
var actionDo = map[string][]string{
	"s3-action":  {"get", "put", "delete"},
	"ec2-action": {"start", "stop", "reboot"},
	"asg-action": {"start", "stop", "refresh", "set"},
	"rds-action": {"stop", "start", "reboot", "snapshot"},
	// disable switches the matching rules off and writes the yumdrake:resume
	// tag on each; enable switches on only the rules that carry the tag.
	"events-rule":      {"disable", "enable"},
	ActionEKSNodegroup: {EKSUpdateVersion, EKSScale},
}

// asgActionFieldDo maps an asg-action field to the do values that take it.
var asgActionFieldDo = map[string][]string{
	"count":   {"start"},
	"min":     {"set"},
	"max":     {"set"},
	"desired": {"set"},
}

// eksNodegroupFieldDo maps an eks-nodegroup field to the do values that take it.
var eksNodegroupFieldDo = map[string][]string{
	"kubernetes_version": {EKSUpdateVersion},
	"release_version":    {EKSUpdateVersion},
	"min":                {EKSScale},
	"max":                {EKSScale},
	"desired":            {EKSScale},
}

// actionFieldDo maps an action with a do field to the do values each of its
// optional fields takes.
var actionFieldDo = map[string]map[string][]string{
	"s3-action":        s3ActionFieldDo,
	"asg-action":       asgActionFieldDo,
	ActionEKSNodegroup: eksNodegroupFieldDo,
}

// MaxGroupSize is the largest min, max and desired of an asg-action set or an
// ecs-scale step.
const MaxGroupSize = 10000

// Limits of a log-check step.
const (
	MaxLogPatternLength = 500 // characters
	MaxLogMatches       = 10000
	MinLogWatch         = time.Minute
	MaxLogWatch         = time.Hour
)

// Limits of the command of an ecs-run-task step.
const (
	MaxCommandItems      = 50
	MaxCommandItemLength = 1024 // characters
)

// Limits of the entrypoint of an ecs-run-task step.
const (
	MaxEntrypointItems      = 10
	MaxEntrypointItemLength = 1024 // characters
)

// SelectorKind says which service block the step's action looks resources up
// in: "ec2", "asg", "rds", "lambda", "events", "health" (a verify step with health),
// "logs" (a logs block or an ECS service), or "" for an action that uses none.
func (s Step) SelectorKind() string {
	switch s.Use {
	case "ec2-action", "ssm-command":
		return "ec2"
	case "asg-action":
		return "asg"
	case "rds-action":
		return "rds"
	case "lambda-deploy", "lambda-invoke", ActionLambdaAlias, ActionLambdaShift, ActionLambdaCheck:
		return "lambda"
	case "events-rule":
		return "events"
	case "verify":
		if s.Health {
			return "health"
		}
	case "log-check":
		return "logs"
	}
	return ""
}

// AppliesTo says whether the step runs for a service with the environment
// block env. ec2-action, asg-action, rds-action, events-rule and the Lambda actions need the
// matching block; every other action applies to every service.
func (s Step) AppliesTo(env ServiceEnv) bool {
	switch s.SelectorKind() {
	case "ec2":
		return env.HasEC2()
	case "asg":
		return env.HasASG()
	case "rds":
		return env.HasRDS()
	case "lambda":
		return env.HasLambda()
	case "events":
		return env.HasEvents()
	case "health":
		return env.HasHealth()
	case "logs":
		return env.HasLogs() || env.HasECS()
	}
	return true
}

// WithHealth returns the step with the address and answer of the health block
// where a verify step with health: true names none of its own: the step's
// expect_status and expect_text win over the block's. Any other step comes back
// as it is. The result still has its placeholders; Expand fills them in.
func (s Step) WithHealth(block *HealthBlock) Step {
	if s.Use != "verify" || !s.Health || block == nil {
		return s
	}
	s.URL = block.URL
	if s.ExpectStatus == 0 {
		s.ExpectStatus = block.ExpectStatus
	}
	if s.ExpectText == "" {
		s.ExpectText = block.ExpectText
	}
	return s
}

// RunsFor says whether the step runs for a service with the environment block
// env and the placeholder values of that service in the run's environment: the
// block rule of AppliesTo and, when the step has a when, that it holds. The
// error is for a when that does not parse or uses a placeholder without a value.
func (s Step) RunsFor(env ServiceEnv, values map[string]string) (bool, error) {
	if !s.AppliesTo(env) {
		return false, nil
	}
	if s.When == "" {
		return true, nil
	}
	condition, err := ParseCondition(s.When)
	if err != nil {
		return false, fmt.Errorf("when: %w", err)
	}
	holds, err := condition.Holds(values)
	if err != nil {
		return false, fmt.Errorf("when: %w", err)
	}
	return holds, nil
}

// maybeRunsFor is RunsFor for the checks made when the files are read: a when
// that reads an input is taken as maybe true, because the person decides it
// when starting a run, so its other checks are made and it never "never runs".
func (s Step) maybeRunsFor(env ServiceEnv, values map[string]string) (bool, error) {
	if s.WhenUsesInput() {
		return s.AppliesTo(env), nil
	}
	return s.RunsFor(env, values)
}

// StepFieldUses lists the actions that take a field, nil for a field every
// action takes.
func StepFieldUses(field string) []string { return append([]string(nil), stepFieldUses[field]...) }

// Limits of the new step fields.
const (
	MaxWorkspacePath       = 512
	MaxCodeBytes           = 16 * 1024
	DefaultMaxObjects      = 10000
	MaxMaxObjects          = 100000 // what a plan can list under one target (resolve.MaxListedObjects)
	DefaultRunCodeCPU      = 2048
	DefaultRunCodeMemory   = 4096
	DefaultRetries         = 2
	MaxRetries             = 5
	DefaultExpectStatus    = 200
	maxEnvEntries          = 64
	maxSecretEntries       = 32
	maxEnvValueBytes       = 4096
	maxListEntries         = 100
	maxStepsPerJob         = 200
	maxNeedsPerStep        = 50
	maxGroupsPerJob        = 100
	maxServicesPerGroup    = 200
	maxEnvironmentsPerSvc  = 50
	maxPatternLength       = 256
	maxHeaderValueLength   = 256
	maxVarNameLength       = 32
	maxVarValueLength      = 256
	maxVarsPerEnvironment  = 64
	minSelectorTags        = 1
	maxSelectorTags        = 10
	maxTagKeyLength        = 128
	maxTagValueLength      = 256
	maxExpectTextBytes     = 1024
	MaxPayloadChars        = 6000
	maxAliasLength         = 128
	maxFunctionNameLength  = 64
	defaultInvalidateAllOf = "/*"

	// DefaultInvokeTimeout and MaxInvokeTimeout bound a lambda-invoke step; the
	// longest is Lambda's own limit.
	DefaultInvokeTimeout = time.Minute
	MaxInvokeTimeout     = 15 * time.Minute

	// DefaultWorkflowTimeout and MaxWorkflowTimeout bound a github-workflow step.
	DefaultWorkflowTimeout = 30 * time.Minute
	MaxWorkflowTimeout     = 6 * time.Hour

	// DefaultRunJobTimeout and MaxRunJobTimeout bound a run-job step: how long
	// the leg waits for the child run.
	DefaultRunJobTimeout = 2 * time.Hour
	MaxRunJobTimeout     = 12 * time.Hour
	// MaxRunJobDepth is how many levels of run-job one job may start below it.
	MaxRunJobDepth = 3

	// Limits of the inputs of a github-workflow step.
	MaxWorkflowInputs     = 10
	MaxWorkflowInputChars = 1000
)

// SecretNameValid reports whether name is a valid secret name: lower-case
// letters, digits and underscores, starting with a letter, at most 63 long.
func SecretNameValid(name string) bool {
	return secretNamePattern.MatchString(name)
}

var (
	envVarNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	secretNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	varNamePattern    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	digestPattern     = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	imagePattern      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]{0,254}$`)
	bucketNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	// An ECR repository name, as AWS allows it; the length is checked apart.
	repositoryNamePattern = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)
	// A container image tag.
	imageTagPattern     = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	distributionPattern = regexp.MustCompile(`^arn:aws:cloudfront::(\d{12}):distribution/[A-Z0-9]+$`)
	// functionNamePattern is Lambda's rule for a function name (not an ARN, no qualifier).
	functionNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// logGroupNamePattern is what CloudWatch allows in a log group name.
	logGroupNamePattern = regexp.MustCompile(`^[.\-_/#A-Za-z0-9]{1,512}$`)
	aliasPattern        = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	versionNumberRegexp = regexp.MustCompile(`^[0-9]+$`)
)

// AliasProblem is "" when name is a Lambda alias name: letters, digits, "-"
// and "_", at most 128 characters, and not only digits (that would be a
// version number).
func AliasProblem(name string) string {
	if !aliasPattern.MatchString(name) || versionNumberRegexp.MatchString(name) {
		return fmt.Sprintf("alias %q is invalid: use letters, digits, - and _ (at most %d characters), not only digits", name, maxAliasLength)
	}
	return ""
}

// QualifierProblem is "" when qualifier is an alias name or a version number.
func QualifierProblem(qualifier string) string {
	if aliasPattern.MatchString(qualifier) {
		return ""
	}
	return fmt.Sprintf("qualifier %q is invalid: use an alias name or a version number", qualifier)
}

// DefaultInvalidationPaths is what cf-invalidation invalidates when it names no paths.
func DefaultInvalidationPaths() []string { return []string{defaultInvalidateAllOf} }

// ValidWorkspacePath checks a path of the run's workspace: relative,
// "/"-separated, without empty, "." or ".." segments, backslashes, control
// characters or braces, at most 512 characters. The workspace package and the
// parser share it.
func ValidWorkspacePath(p string) error {
	switch {
	case p == "":
		return errors.New("must not be empty")
	case len(p) > MaxWorkspacePath:
		return fmt.Errorf("is longer than %d characters", MaxWorkspacePath)
	case strings.HasPrefix(p, "/"):
		return errors.New("must be relative: no leading /")
	case strings.ContainsRune(p, '\\'):
		return errors.New("must not contain a backslash")
	case strings.ContainsAny(p, "{}"):
		return errors.New("must not contain braces: placeholders are not allowed in a workspace path")
	case strings.IndexFunc(p, unicode.IsControl) >= 0:
		return errors.New("must not contain control characters")
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return errors.New(`must not have an empty, "." or ".." segment`)
		}
	}
	return nil
}

// FargateSizeProblem is "" when cpu and memory (MiB) form a Fargate size.
func FargateSizeProblem(cpu, memory int) string {
	type span struct{ low, high, step int }
	sizes := map[int]span{
		256: {512, 2048, 512}, 512: {1024, 4096, 1024}, 1024: {2048, 8192, 1024}, 2048: {4096, 16384, 1024},
		4096: {8192, 30720, 1024}, 8192: {16384, 61440, 4096}, 16384: {32768, 122880, 8192},
	}
	s, ok := sizes[cpu]
	if !ok {
		return fmt.Sprintf("cpu %d is not a Fargate size: use 256, 512, 1024, 2048, 4096, 8192 or 16384", cpu)
	}
	if memory < s.low || memory > s.high || (memory-s.low)%s.step != 0 {
		return fmt.Sprintf("memory %d is not available with cpu %d: use %d to %d MiB in steps of %d", memory, cpu, s.low, s.high, s.step)
	}
	return ""
}

// ImageProblem is "" when image names a tag or digest and the tag is not latest.
func ImageProblem(image string) string {
	if !imagePattern.MatchString(image) {
		return fmt.Sprintf("image %q is not a valid image reference", image)
	}
	ref, digest, hasDigest := strings.Cut(image, "@")
	if hasDigest && !digestPattern.MatchString(digest) {
		return fmt.Sprintf("image %q: a digest must look like sha256:<64 hex characters>", image)
	}
	last := ref[strings.LastIndex(ref, "/")+1:]
	_, tag, hasTag := strings.Cut(last, ":")
	switch {
	case !hasTag && !hasDigest:
		return fmt.Sprintf("image %q needs an explicit tag or digest", image)
	case hasTag && tag == "":
		return fmt.Sprintf("image %q has an empty tag", image)
	case tag == "latest" && !hasDigest:
		return fmt.Sprintf("image %q uses the latest tag, which moves: pin a tag or a digest", image)
	}
	return ""
}

// S3Location is a parsed s3://<bucket>/<key>.
type S3Location struct{ Bucket, Key string }

// ParseS3Location parses a filled-in s3:// location. The key may be empty (the
// bucket root); callers that need one say so.
func ParseS3Location(value string) (S3Location, error) {
	rest, ok := strings.CutPrefix(value, "s3://")
	bucket, key, hasKey := strings.Cut(rest, "/")
	if !ok || !hasKey || !bucketNamePattern.MatchString(bucket) {
		return S3Location{}, fmt.Errorf("%q is not s3://<bucket>/<key> with a valid bucket name", value)
	}
	return S3Location{Bucket: bucket, Key: key}, nil
}

// s3TemplateKey returns the key part of a not yet filled in s3 location, and
// whether the text has the s3://<bucket>/ shape at all.
func s3TemplateKey(value string) (key string, ok bool) {
	rest, hasScheme := strings.CutPrefix(value, "s3://")
	bucket, key, hasKey := strings.Cut(rest, "/")
	return key, hasScheme && hasKey && bucket != ""
}

// templateField is one string of a step that takes placeholders. A jsonText
// field is JSON written with braces of its own, so only {name} with a valid
// placeholder name is a placeholder in it and every other brace is literal.
type templateField struct {
	name     string
	value    *string
	jsonText bool
	// copied: value points at a copy of a map entry, so writing through it
	// changes nothing; Expand fills such fields itself.
	copied bool
}

// names lists the placeholder names the field uses.
func (f templateField) names() ([]string, error) {
	if f.jsonText {
		return JSONTemplateNames(*f.value), nil
	}
	return TemplateNames(*f.value)
}

// fill replaces the placeholders of the field, except the outputs of steps
// (see SubstituteKeepingOutputs).
func (f templateField) fill(cache *templateCache, values map[string]string) (string, error) {
	if f.jsonText {
		return SubstituteJSONText(*f.value, values)
	}
	return cache.substituteKeepingOutputs(*f.value, values)
}

// templateFields lists the fields of s that take placeholders. It points into
// s, so substitution through it changes s.
func (s *Step) templateFields() []templateField {
	var fields []templateField
	add := func(name string, value *string) { fields = append(fields, templateField{name: name, value: value}) }
	addCopy := func(name, value string) {
		fields = append(fields, templateField{name: name, value: &value, copied: true})
	}
	switch s.Use {
	case "s3-action":
		switch s.Do {
		case "get":
			add("from", &s.From)
			add("from_account", &s.FromAccount)
		case "put":
			add("to", &s.To)
			add("to_account", &s.ToAccount)
		case "delete":
			add("target", &s.Target)
			add("account", &s.Account)
		}
	case "asg-action":
		if s.Do == "set" {
			add("min", &s.Min)
			add("max", &s.Max)
			add("desired", &s.Desired)
		}
	case "ecs-scale":
		add("min", &s.Min)
		add("max", &s.Max)
		add("desired", &s.Desired)
	case "ecs-run-task":
		for i := range s.Command {
			add(fmt.Sprintf("command[%d]", i), &s.Command[i])
		}
	case "git-checkout", "github-workflow":
		add("ref", &s.Ref)
		for name := range s.Inputs {
			addCopy("inputs "+name, s.Inputs[name])
		}
	case "run-job":
		for name := range s.Inputs {
			addCopy("inputs "+name, s.Inputs[name])
		}
		for name := range s.GroupVersions {
			addCopy("versions "+name, s.GroupVersions[name])
		}
	case UseSnykCheck:
		add("image", &s.Image)
	case "ecr-promote":
		add("from", &s.From)
		add("from_account", &s.FromAccount)
		add("from_region", &s.FromRegion)
		add("tag", &s.Tag)
	case "lambda-deploy":
		if strings.HasPrefix(s.From, "s3://") {
			add("from", &s.From)
		}
	case "lambda-invoke":
		fields = append(fields, templateField{name: "payload", value: &s.Payload, jsonText: true})
	case ActionHTTPRequest:
		add("url", &s.URL)
		for _, name := range sortedStringKeys(s.Headers) {
			addCopy(httpRequestHeaderField+name, s.Headers[name])
		}
		fields = append(fields, templateField{name: "body", value: &s.Body, jsonText: true})
	case "run-code", "ssm-command":
		for _, name := range sortedStringKeys(s.Env) {
			addCopy("env "+name, s.Env[name])
		}
	case ActionTerragruntPlan, ActionTerragruntApply:
		add("path", &s.Path)
	case "s3-publish":
		add("to", &s.To)
		add("to_account", &s.ToAccount)
	case "cf-invalidation":
		add("distribution", &s.Distribution)
		for i := range s.Distributions {
			add(fmt.Sprintf("distributions[%d]", i), &s.Distributions[i])
		}
		for i := range s.Paths {
			add(fmt.Sprintf("paths[%d]", i), &s.Paths[i])
		}
	case "cf-origin":
		add("distribution", &s.Distribution)
		add("behaviour", &s.Behaviour)
		add("origin", &s.Origin)
	case "route53-record":
		add("zone", &s.Zone)
		add("zone_account", &s.ZoneAccount)
		add("record", &s.Record)
		for _, set := range sortedStringKeys(s.Weights) {
			addCopy("weights "+set, s.Weights[set])
		}
		if s.AliasTarget != nil {
			add("alias_target name", &s.AliasTarget.Name)
			add("alias_target zone", &s.AliasTarget.Zone)
		}
	case UseTerraDuckTelApply, UseTerraDuckTelPlan, UseTerraDuckTelDrift:
		fields = append(fields, s.terraDuckTelTemplateFields()...)
	case ActionHelmDiff, ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall:
		fields = append(fields, s.helmTemplateFields()...)
	case ActionK8sJob, ActionK8sRestart, ActionK8sScale, ActionK8sShutdown, ActionK8sResume, ActionK8sWait, ActionK8sApply, ActionK8sCronJob:
		fields = append(fields, s.k8sTemplateFields()...)
	case ActionEKSNodegroup, ActionEKSAddon:
		fields = append(fields, s.eksTemplateFields()...)
	case "verify":
		add("url", &s.URL)
	case "log-check":
		add("pattern", &s.Pattern)
	case "slack-message":
		add("text", &s.Text)
	}
	return fields
}

// Placeholders lists the placeholder names the fields of the step write, in
// order, with repeats.
func (s Step) Placeholders() []string {
	var names []string
	for _, field := range s.templateFields() {
		if found, err := field.names(); err == nil {
			names = append(names, found...)
		}
	}
	return names
}

// UsesPlaceholder says whether a field of the step writes {name}.
func (s Step) UsesPlaceholder(name string) bool {
	for _, field := range s.templateFields() {
		names, err := field.names()
		if err == nil && contains(names, name) {
			return true
		}
	}
	return false
}

// Expand returns a copy of the step with every placeholder filled in.
func (s Step) Expand(values map[string]string) (Step, error) {
	return s.expandWith(nil, values)
}

// expandWith is Expand with the templates parsed through cache (nil parses
// each time). The result is the same.
func (s Step) expandWith(cache *templateCache, values map[string]string) (Step, error) {
	out := s
	out.Env = nil
	if s.Env != nil {
		out.Env = make(map[string]string, len(s.Env))
		for name, value := range s.Env {
			out.Env[name] = value
		}
	}
	out.Inputs = nil
	if s.Inputs != nil {
		out.Inputs = make(map[string]string, len(s.Inputs))
		for name, value := range s.Inputs {
			out.Inputs[name] = value
		}
	}
	out.Headers = nil
	if s.Headers != nil {
		out.Headers = make(map[string]string, len(s.Headers))
		for name, value := range s.Headers {
			out.Headers[name] = value
		}
	}
	out.GroupVersions = nil
	if s.GroupVersions != nil {
		out.GroupVersions = make(map[string]string, len(s.GroupVersions))
		for name, value := range s.GroupVersions {
			out.GroupVersions[name] = value
		}
	}
	out.Weights = nil
	if s.Weights != nil {
		out.Weights = make(map[string]string, len(s.Weights))
		for set, weight := range s.Weights {
			out.Weights[set] = weight
		}
	}
	if s.AliasTarget != nil {
		target := *s.AliasTarget
		out.AliasTarget = &target
	}
	if s.EKS != nil {
		eks := *s.EKS
		out.EKS = &eks
	}
	out.Paths = append([]string(nil), s.Paths...)
	out.Distributions = append([]string(nil), s.Distributions...)
	out.Command = append([]string(nil), s.Command...)
	out.Entrypoint = append([]string(nil), s.Entrypoint...)
	var problems []string
	switch out.Use {
	case "run-code", "ssm-command":
		for name, value := range out.Env {
			filled, err := cache.substituteKeepingOutputs(value, values)
			if err != nil {
				problems = append(problems, fmt.Sprintf("env %s: %v", name, err))
				continue
			}
			out.Env[name] = filled
		}
	case "github-workflow":
		if filled, err := cache.substitute(out.Ref, values); err != nil {
			problems = append(problems, fmt.Sprintf("ref: %v", err))
		} else {
			out.Ref = filled
		}
		for name, value := range out.Inputs {
			filled, err := cache.substitute(value, values)
			if err != nil {
				problems = append(problems, fmt.Sprintf("inputs %s: %v", name, err))
				continue
			}
			out.Inputs[name] = filled
		}
	case "route53-record":
		problems = append(problems, out.expandRoute53Record(cache, values)...)
	case UseTerraDuckTelApply, UseTerraDuckTelPlan, UseTerraDuckTelDrift:
		problems = append(problems, out.expandTerraDuckTel(cache, values)...)
	case ActionHelmDiff, ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall:
		problems = append(problems, out.expandHelm(cache, values)...)
	case ActionK8sJob, ActionK8sRestart, ActionK8sScale, ActionK8sShutdown, ActionK8sResume, ActionK8sWait, ActionK8sApply, ActionK8sCronJob:
		problems = append(problems, out.expandK8s(cache, values)...)
	case "run-job":
		for name, value := range out.Inputs {
			filled, err := cache.substitute(value, values)
			if err != nil {
				problems = append(problems, fmt.Sprintf("inputs %s: %v", name, err))
				continue
			}
			out.Inputs[name] = filled
		}
		for name, value := range out.GroupVersions {
			filled, err := cache.substitute(value, values)
			if err != nil {
				problems = append(problems, fmt.Sprintf("versions %s: %v", name, err))
				continue
			}
			out.GroupVersions[name] = filled
		}
	case ActionHTTPRequest:
		for _, field := range out.templateFields() {
			filled, err := field.fill(cache, values)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", field.name, err))
				continue
			}
			if header, isHeader := strings.CutPrefix(field.name, httpRequestHeaderField); isHeader {
				out.Headers[header] = filled
				continue
			}
			if field.copied {
				problems = append(problems, fmt.Sprintf("%s: Expand does not fill this field", field.name))
				continue
			}
			*field.value = filled
		}
	default:
		for _, field := range out.templateFields() {
			filled, err := field.fill(cache, values)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s: %v", field.name, err))
				continue
			}
			if field.copied {
				problems = append(problems, fmt.Sprintf("%s: Expand does not fill this field", field.name))
				continue
			}
			*field.value = filled
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return Step{}, errors.New(strings.Join(problems, "; "))
	}
	return out, nil
}

// CheckExpanded checks the shape of a step whose placeholders are filled in:
// the accounts, S3 locations, distribution, paths and URL that the text of the
// job could only check once the values were known. Each result is one problem.
func (s Step) CheckExpanded() []string {
	var problems []string
	account := func(field, value string) {
		if value != "" && !awsAccountPattern.MatchString(value) {
			problems = append(problems, fmt.Sprintf("%s %q is not an AWS account id (exactly 12 digits) once the placeholders are filled in", field, value))
		}
	}
	location := func(field, value string, needKey, needSlash bool) {
		loc, err := ParseS3Location(value)
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("%s is invalid once the placeholders are filled in: %v", field, err))
		case needKey && loc.Key == "":
			problems = append(problems, fmt.Sprintf("%s %q has an empty key once the placeholders are filled in", field, value))
		case needSlash && loc.Key != "" && !strings.HasSuffix(loc.Key, "/"):
			problems = append(problems, fmt.Sprintf("%s %q must end with / once the placeholders are filled in", field, value))
		}
	}
	switch s.Use {
	case "s3-action":
		switch s.Do {
		case "get":
			location("from", s.From, false, false)
			account("from_account", s.FromAccount)
		case "put":
			location("to", s.To, false, false)
			account("to_account", s.ToAccount)
		case "delete":
			location("target", s.Target, true, false)
			account("account", s.Account)
		}
	case "s3-publish":
		location("to", s.To, true, true)
		account("to_account", s.ToAccount)
	case "cf-invalidation":
		if len(s.Distributions) == 0 && !distributionPattern.MatchString(s.Distribution) {
			problems = append(problems, fmt.Sprintf("distribution %q is not a CloudFront distribution ARN (arn:aws:cloudfront::<account>:distribution/<id>) once the placeholders are filled in", s.Distribution))
		}
		seen := map[string]bool{}
		for i, arn := range s.Distributions {
			if !distributionPattern.MatchString(arn) {
				problems = append(problems, fmt.Sprintf("distributions[%d] %q is not a CloudFront distribution ARN (arn:aws:cloudfront::<account>:distribution/<id>) once the placeholders are filled in", i, arn))
			} else if seen[arn] {
				problems = append(problems, fmt.Sprintf("distributions[%d] %q is listed twice once the placeholders are filled in", i, arn))
			}
			seen[arn] = true
		}
		for _, p := range s.Paths {
			if !strings.HasPrefix(p, "/") {
				problems = append(problems, fmt.Sprintf("paths item %q must start with / once the placeholders are filled in", p))
			}
		}
	case "route53-record":
		problems = append(problems, s.checkRoute53Expanded()...)
	case UseTerraDuckTelApply, UseTerraDuckTelPlan, UseTerraDuckTelDrift:
		problems = append(problems, s.checkTerraDuckTelExpanded()...)
	case ActionHelmDiff, ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall:
		problems = append(problems, s.checkHelmExpanded()...)
	case ActionK8sJob, ActionK8sRestart, ActionK8sScale, ActionK8sShutdown, ActionK8sResume, ActionK8sWait, ActionK8sApply, ActionK8sCronJob:
		problems = append(problems, s.checkK8sExpanded()...)
	case ActionEKSNodegroup, ActionEKSAddon:
		problems = append(problems, s.checkEKSExpanded()...)
	case "cf-origin":
		if !distributionPattern.MatchString(s.Distribution) {
			problems = append(problems, fmt.Sprintf("distribution %q is not a CloudFront distribution ARN (arn:aws:cloudfront::<account>:distribution/<id>) once the placeholders are filled in", s.Distribution))
		}
		if problem := BehaviourProblem(s.Behaviour); problem != "" {
			problems = append(problems, problem+" once the placeholders are filled in")
		}
		if problem := OriginIDProblem(s.Origin); problem != "" {
			problems = append(problems, problem+" once the placeholders are filled in")
		}
	case "verify":
		if s.URL != "" {
			if u, err := url.Parse(s.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				problems = append(problems, fmt.Sprintf("url %q is not an http or https address once the placeholders are filled in", s.URL))
			}
		}
	case "asg-action":
		if s.Do == "set" {
			problems = append(problems, s.checkGroupSizes()...)
		}
	case UseSnykCheck:
		if problem := SnykImageProblem(s.Image); problem != "" {
			problems = append(problems, problem+" once the placeholders are filled in")
		}
	case "ecr-promote":
		if !repositoryNamePattern.MatchString(s.From) || len(s.From) < 2 || len(s.From) > 256 {
			problems = append(problems, fmt.Sprintf("from %q is not an ECR repository name (lower-case letters, digits, '.', '_', '-' and '/', 2 to 256 characters) once the placeholders are filled in", s.From))
		}
		account("from_account", s.FromAccount)
		if s.FromRegion != "" && !awsRegionPattern.MatchString(s.FromRegion) {
			problems = append(problems, fmt.Sprintf("from_region %q is not an AWS region such as eu-central-1 once the placeholders are filled in", s.FromRegion))
		}
		if s.Tag != "" && !imageTagPattern.MatchString(s.Tag) {
			problems = append(problems, fmt.Sprintf("tag %q is not an image tag (letters, digits, '_', '.', '-'; at most 128 characters; not starting with '.' or '-') once the placeholders are filled in", s.Tag))
		}
	case "lambda-deploy":
		if strings.HasPrefix(s.From, "s3://") {
			location("from", s.From, true, false)
			if strings.HasSuffix(s.From, "/") {
				problems = append(problems, fmt.Sprintf("from %q names a folder once the placeholders are filled in: it must name one object", s.From))
			}
		}
	case "lambda-invoke":
		problems = append(problems, s.checkPayload(true)...)
	case ActionHTTPRequest:
		if problem := HTTPRequestURLProblem(s.URL, len(s.Secrets) > 0); problem != "" {
			problems = append(problems, "url "+problem+" once the placeholders are filled in")
		}
		problems = append(problems, s.checkBody(true)...)
		for _, name := range sortedStringKeys(s.Headers) {
			value := s.Headers[name]
			if strings.IndexFunc(value, unicode.IsControl) >= 0 {
				problems = append(problems, fmt.Sprintf("header %q has a control character once the placeholders are filled in", name))
			} else if length := utf8.RuneCountInString(value); length > MaxHTTPRequestHeaderValue {
				problems = append(problems, fmt.Sprintf("header %q is %d characters once the placeholders are filled in, at most %d are allowed", name, length, MaxHTTPRequestHeaderValue))
			}
		}
	case "ecs-scale":
		problems = append(problems, s.checkGroupSizes()...)
	case "ecs-run-task":
		for i, item := range s.Command {
			if n := utf8.RuneCountInString(item); n > MaxCommandItemLength {
				problems = append(problems, fmt.Sprintf("command item %d is %d characters once the placeholders are filled in, at most %d are allowed", i, n, MaxCommandItemLength))
			}
		}
	case "log-check":
		if length := utf8.RuneCountInString(s.Pattern); length == 0 {
			problems = append(problems, "pattern is empty once the placeholders are filled in")
		} else if length > MaxLogPatternLength {
			problems = append(problems, fmt.Sprintf("pattern is %d characters once the placeholders are filled in, at most %d are allowed", length, MaxLogPatternLength))
		} else if strings.IndexFunc(s.Pattern, unicode.IsControl) >= 0 {
			problems = append(problems, "pattern has a control character once the placeholders are filled in")
		}
	case "slack-message":
		if strings.TrimSpace(s.Text) == "" {
			problems = append(problems, "text is empty once the placeholders are filled in")
		}
	case "git-checkout":
		if problem := RefProblem(s.Ref); problem != "" {
			problems = append(problems, fmt.Sprintf("ref %q %s once the placeholders are filled in", s.Ref, problem))
		}
	case "github-workflow":
		if s.Ref != "" {
			if problem := RefProblem(s.Ref); problem != "" {
				problems = append(problems, fmt.Sprintf("ref %q %s once the placeholders are filled in", s.Ref, problem))
			} else if problem := commitIDProblem(s.Ref); problem != "" {
				problems = append(problems, fmt.Sprintf("ref %q %s once the placeholders are filled in", s.Ref, problem))
			}
		}
		names := make([]string, 0, len(s.Inputs))
		for name := range s.Inputs {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if length := utf8.RuneCountInString(s.Inputs[name]); length > MaxWorkflowInputChars {
				problems = append(problems, fmt.Sprintf("input %s is %d characters once the placeholders are filled in, at most %d are allowed", name, length, MaxWorkflowInputChars))
			}
		}
	case ActionTerragruntPlan, ActionTerragruntApply:
		if problem := TerragruntPathProblem(s.TerragruntPath()); problem != "" {
			problems = append(problems, fmt.Sprintf("path %q is invalid once the placeholders are filled in: it %s", s.Path, problem))
		}
	case "run-code", "ssm-command":
		for name, value := range s.Env {
			if len(value) > maxEnvValueBytes {
				problems = append(problems, fmt.Sprintf("env %s is longer than %d bytes once the placeholders are filled in", name, maxEnvValueBytes))
			}
		}
	}
	return problems
}

// checkPayload checks the payload of a lambda-invoke step: valid JSON of at
// most MaxPayloadChars characters. when says at which stage it is checked.
func (s Step) checkPayload(filledIn bool) []string {
	return checkJSONText("payload", s.EffectivePayload(), MaxPayloadChars, filledIn)
}

// checkBody checks the body of an http-request step the same way: valid JSON of
// at most MaxHTTPRequestBodyChars characters. No body is nothing to check.
func (s Step) checkBody(filledIn bool) []string {
	if s.Body == "" {
		return nil
	}
	return checkJSONText("body", s.Body, MaxHTTPRequestBodyChars, filledIn)
}

// checkJSONText checks a field that holds JSON text, called field in the
// problems: valid JSON of at most limit characters.
func checkJSONText(field, text string, limit int, filledIn bool) []string {
	var problems []string
	if length := utf8.RuneCountInString(text); length > limit {
		if filledIn {
			problems = append(problems, fmt.Sprintf("%s is %d characters once the placeholders are filled in, at most %d are allowed", field, length, limit))
		} else {
			problems = append(problems, fmt.Sprintf("%s is %d characters, at most %d are allowed", field, length, limit))
		}
	}
	switch {
	case json.Valid([]byte(text)):
	case filledIn:
		problems = append(problems, field+" is not valid JSON once the placeholders are filled in: a value that holds a quote or a brace can break it")
	default:
		problems = append(problems, field+" is not valid JSON")
	}
	return problems
}

// EffectivePayload is payload or {}.
func (s Step) EffectivePayload() string {
	if s.Payload == "" {
		return "{}"
	}
	return s.Payload
}

// EffectiveInvokeTimeout is timeout or the default of a lambda-invoke step.
func (s Step) EffectiveInvokeTimeout() time.Duration {
	if s.Timeout == 0 {
		return DefaultInvokeTimeout
	}
	return s.Timeout
}

// EffectiveRunJobTimeout is timeout or the default of a run-job step.
func (s Step) EffectiveRunJobTimeout() time.Duration {
	if s.Timeout == 0 {
		return DefaultRunJobTimeout
	}
	return s.Timeout
}

// EffectiveWorkflowTimeout is timeout or the default of a github-workflow step.
func (s Step) EffectiveWorkflowTimeout() time.Duration {
	if s.Timeout == 0 {
		return DefaultWorkflowTimeout
	}
	return s.Timeout
}

// checkGroupSizes checks the filled-in min, max and desired of an asg-action
// set or an ecs-scale step: each a whole number from 0 to MaxGroupSize and, among those given,
// min <= desired <= max.
func (s Step) checkGroupSizes() []string {
	var problems []string
	values := map[string]int{}
	for _, field := range []struct{ name, text string }{{"min", s.Min}, {"max", s.Max}, {"desired", s.Desired}} {
		if field.text == "" {
			continue
		}
		number, err := strconv.Atoi(field.text)
		if err != nil || number < 0 || number > MaxGroupSize || field.text != strconv.Itoa(number) {
			problems = append(problems, fmt.Sprintf("%s %q is not a whole number between 0 and %d once the placeholders are filled in", field.name, field.text, MaxGroupSize))
			continue
		}
		values[field.name] = number
	}
	for _, pair := range [][2]string{{"min", "desired"}, {"desired", "max"}, {"min", "max"}} {
		low, haveLow := values[pair[0]]
		high, haveHigh := values[pair[1]]
		if haveLow && haveHigh && low > high {
			problems = append(problems, fmt.Sprintf("%s %d is above %s %d once the placeholders are filled in: min must not be above desired, nor desired above max", pair[0], low, pair[1], high))
		}
	}
	return problems
}

// InvalidationDistributions lists the distribution ARNs a cf-invalidation step
// names, whether it wrote distribution or distributions.
func (s Step) InvalidationDistributions() []string {
	if len(s.Distributions) > 0 {
		return s.Distributions
	}
	if s.Distribution == "" {
		return nil
	}
	return []string{s.Distribution}
}

// DistributionAccount returns the account id inside a filled-in distribution ARN.
func DistributionAccount(arn string) (string, bool) {
	m := distributionPattern.FindStringSubmatch(arn)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// DistributionID returns the distribution id inside a filled-in distribution ARN.
func DistributionID(arn string) (string, bool) {
	if _, ok := DistributionAccount(arn); !ok {
		return "", false
	}
	return arn[strings.LastIndex(arn, "/")+1:], true
}

// AccountFields lists the account ids a filled-in step names, with the field
// each came from: the explicit account fields and the account in a distribution
// ARN. A field left out names the environment's own account and is not listed.
func (s Step) AccountFields() map[string]string {
	fields := map[string]string{}
	for _, field := range s.appendAccountFields(nil) {
		fields[field.name] = field.account
	}
	return fields
}

type accountField struct{ name, account string }

// appendAccountFields is AccountFields as a list, ordered by field name, that
// a caller can build in a buffer of its own without allocating a map.
func (s Step) appendAccountFields(list []accountField) []accountField {
	add := func(name, value string) {
		if value != "" {
			list = append(list, accountField{name, value})
		}
	}
	switch s.Use {
	case "s3-action":
		add("account", s.Account)
		add("from_account", s.FromAccount)
		add("to_account", s.ToAccount)
	case "ecr-promote":
		add("from_account", s.FromAccount)
	case "s3-publish":
		add("to_account", s.ToAccount)
	case "cf-invalidation":
		if s.Distribution != "" {
			if account, ok := DistributionAccount(s.Distribution); ok {
				add("distribution", account)
			}
		}
		for i, arn := range s.Distributions {
			if account, ok := DistributionAccount(arn); ok {
				add(fmt.Sprintf("distributions[%d]", i), account)
			}
		}
	case "cf-origin", "restore-cf-origin":
		if account, ok := DistributionAccount(s.Distribution); ok {
			add("distribution", account)
		}
	case "route53-record", "restore-route53-record":
		add("zone_account", s.ZoneAccount)
	}
	return list
}

// WrittenS3Locations lists the filled-in S3 locations the step changes: they
// are locked for the run.
func (s Step) WrittenS3Locations() []string {
	switch s.Use {
	case "s3-action":
		switch s.Do {
		case "put":
			return []string{s.To}
		case "delete":
			return []string{s.Target}
		}
	case "s3-publish", "restore-publish":
		return []string{s.To}
	}
	return nil
}

// UsesWorkspace says whether the step reads or writes the run's workspace.
func (s Step) UsesWorkspace() bool {
	switch s.Use {
	case "run-code", "s3-publish", "git-checkout", ActionTerragruntPlan, ActionTerragruntApply,
		ActionHelmDiff, ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall:
		// Every helm step keeps files in the run workspace (inspect folder, act result).
		return true
	case ActionK8sJob, ActionK8sRestart, ActionK8sScale, ActionK8sShutdown, ActionK8sResume, ActionK8sWait, ActionK8sApply, ActionK8sCronJob:
		// Every k8s step keeps a task folder in the run workspace too.
		return true
	case "s3-action":
		return s.Do == "get" || s.Do == "put"
	case "lambda-deploy":
		return s.From != "" && !strings.HasPrefix(s.From, "s3://")
	}
	return false
}

// ActionUsesWorkspace says whether some step of the action uses the workspace;
// an s3-action only does with do: get or put.
func ActionUsesWorkspace(use string) bool {
	return use == "run-code" || IsTerragrunt(use) || use == "s3-publish" || use == "s3-action" || use == "git-checkout" || use == "lambda-deploy" || IsHelm(use) || IsK8s(use)
}

// WorkspaceReads lists the workspace paths the step reads.
func (s Step) WorkspaceReads() []string {
	switch s.Use {
	case "s3-action":
		if s.Do == "put" {
			return []string{s.From}
		}
	case "s3-publish", ActionTerragruntPlan, ActionTerragruntApply:
		return []string{s.From}
	case ActionHelmDiff, ActionHelmUpgrade, ActionK8sJob, ActionK8sApply:
		if s.From != "" {
			return []string{s.From}
		}
	case "lambda-deploy":
		if s.UsesWorkspace() {
			return []string{s.From}
		}
	case "run-code":
		if s.Path != "" {
			return []string{s.Path}
		}
	}
	return nil
}

// WorkspaceWrites lists the workspace paths the step writes.
func (s Step) WorkspaceWrites() []string {
	switch s.Use {
	case "s3-action":
		if s.Do == "get" {
			return []string{s.To}
		}
	case "git-checkout":
		return []string{s.To}
	case "run-code":
		return append([]string(nil), s.Keep...)
	}
	return nil
}

// WorkspaceCovers says whether writing the workspace path written makes read
// available. Only the same path does: the workspace finds an entry by its exact
// path, so a folder entry "a" does not hold an entry "a/b", and "a/b" does not
// make "a" available.
func WorkspaceCovers(written, read string) bool {
	return written == read
}

// WorkspaceUnder says whether the workspace entry lies in, is, or contains the
// folder a run-code step runs in. That step works on a disk, not on single
// entries: it is handed every entry at or below its path, and the entry that
// holds its path when a folder above it was written.
func WorkspaceUnder(entry, folder string) bool {
	return entry == folder || strings.HasPrefix(entry, folder+"/") || strings.HasPrefix(folder, entry+"/")
}

// Defaults of optional fields, so no caller repeats them.

// EffectiveMaxObjects is max_objects or its default.
func (s Step) EffectiveMaxObjects() int {
	if s.MaxObjects == 0 {
		return DefaultMaxObjects
	}
	return s.MaxObjects
}

// EffectiveExpectStatus is expect_status or 200.
func (s Step) EffectiveExpectStatus() int {
	if s.ExpectStatus == 0 {
		return DefaultExpectStatus
	}
	return s.ExpectStatus
}

// EffectiveInvalidationPaths is paths or ["/*"].
func (s Step) EffectiveInvalidationPaths() []string {
	if len(s.Paths) == 0 {
		return DefaultInvalidationPaths()
	}
	return s.Paths
}

// EffectiveCPU and EffectiveMemory are the Fargate size of a run-code or
// Terragrunt step.
func (s Step) EffectiveCPU() int {
	if s.CPU == 0 {
		return DefaultRunCodeCPU
	}
	return s.CPU
}

// EffectiveMemory is memory (MiB) or its default.
func (s Step) EffectiveMemory() int {
	if s.Memory == 0 {
		return DefaultRunCodeMemory
	}
	return s.Memory
}

// EffectiveRetries is retries_on_interruption or 2.
func (s Step) EffectiveRetries() int {
	if s.RetriesOnInterruption == nil {
		return DefaultRetries
	}
	return *s.RetriesOnInterruption
}

// PublishDeletes is delete or true.
func (s Step) PublishDeletes() bool { return s.Delete == nil || *s.Delete }

// PublishLast is last or ["*.html"].
func (s Step) PublishLast() []string {
	if s.Last == nil {
		return []string{"*.html"}
	}
	return s.Last
}

// ValidGlob says whether pattern is a well-formed glob.
func ValidGlob(pattern string) bool {
	_, err := path.Match(pattern, "")
	return err == nil
}

// GitHubScheme starts a versions.from that lists the branches of a repository.
const GitHubScheme = "github://"

var repoPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*/[A-Za-z0-9._-]+$`)

// ValidRepo checks a GitHub repository written as owner/name.
func ValidRepo(repo string) error {
	_, name, _ := strings.Cut(repo, "/")
	if !repoPattern.MatchString(repo) || name == "." || name == ".." {
		return errors.New("must be owner/name, using letters, digits, '.', '_' and '-'")
	}
	return nil
}

var commitIDPattern = regexp.MustCompile(`^([0-9a-fA-F]{40}|[0-9a-fA-F]{64})$`)

// commitIDProblem is "" unless ref is a commit id, which GitHub refuses as the
// ref a workflow is started on.
func commitIDProblem(ref string) string {
	if commitIDPattern.MatchString(ref) {
		return "is a commit id: GitHub starts a workflow on a branch or tag, so a branch or tag is needed"
	}
	return ""
}

var workflowInputNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,99}$`)

// WorkflowFileProblem is "" when name is the file name of a workflow, such as
// smoke.yml: no path, ending in .yml or .yaml. Otherwise it says what is wrong.
func WorkflowFileProblem(name string) string {
	switch {
	case strings.ContainsAny(name, "{}"):
		return "must be written out: placeholders are not allowed in a workflow file name"
	case strings.ContainsAny(name, "/\\"):
		return "must be a file name such as smoke.yml, without a path"
	case !strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml"):
		return "must end with .yml or .yaml"
	case !workflowFilePattern.MatchString(name):
		return "must be a file name using letters, digits, '.', '_' and '-'"
	}
	return ""
}

var workflowFilePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)

// RefProblem is "" when ref is a branch or tag name GitHub can resolve: not
// empty, at most 255 characters, no space, control character, ~ ^ : ? * [ \ or
// "..", and not starting with "-" or "/" or ending with "/" or ".lock".
func RefProblem(ref string) string {
	switch {
	case ref == "":
		return "is empty"
	case len(ref) > 255:
		return "is longer than 255 characters"
	case strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, "/") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".lock"):
		return "is not a valid branch or tag name"
	case strings.Contains(ref, ".."), strings.Contains(ref, "//"), strings.Contains(ref, "@{"):
		return "is not a valid branch or tag name"
	case strings.ContainsAny(ref, " ~^:?*[\\{}") || strings.IndexFunc(ref, unicode.IsControl) >= 0:
		return "has a character a branch or tag name cannot have"
	}
	return ""
}

// RepositoryRef is an ECR repository: the account that owns it, its region and
// its name.
type RepositoryRef struct{ Account, Region, Name string }

var repositoryURIPattern = regexp.MustCompile(`^(\d{12})\.dkr\.ecr\.([a-z0-9-]+)\.amazonaws\.com/([a-z0-9._/-]+)$`)

// ParseRepositoryURI splits <account>.dkr.ecr.<region>.amazonaws.com/<name>.
func ParseRepositoryURI(uri string) (RepositoryRef, bool) {
	m := repositoryURIPattern.FindStringSubmatch(uri)
	if m == nil {
		return RepositoryRef{}, false
	}
	return RepositoryRef{Account: m[1], Region: m[2], Name: m[3]}, true
}

// PromoteSource is the repository an ecr-promote step copies from, once its
// placeholders are filled in. An account left out is the environment's own, a
// region left out the destination's.
func (s Step) PromoteSource(environmentAccount string, destination RepositoryRef) RepositoryRef {
	source := RepositoryRef{Account: s.FromAccount, Region: s.FromRegion, Name: s.From}
	if source.Account == "" {
		source.Account = environmentAccount
	}
	if source.Region == "" {
		source.Region = destination.Region
	}
	return source
}

// PromoteDestinationProblem is "" when the service's repository is in the
// environment's own account. ecr-promote writes with that account's
// credentials, so a repository elsewhere would be a write the foreign-account
// rules never see.
func PromoteDestinationProblem(environmentAccount, destinationURI string) string {
	destination, ok := ParseRepositoryURI(destinationURI)
	if ok && destination.Account != environmentAccount {
		return fmt.Sprintf("ecr-promote writes to the service's repository, which is in account %s, not the environment's account %s", destination.Account, environmentAccount)
	}
	return ""
}

// PromoteProblem is "" when the filled-in ecr-promote step has something to
// do for a service whose repository in the environment is destinationURI.
// The same repository is a tag operation when tag is given, and nothing to do
// otherwise.
func (s Step) PromoteProblem(environmentAccount, destinationURI string) string {
	if problem := PromoteDestinationProblem(environmentAccount, destinationURI); problem != "" {
		return problem
	}
	destination, ok := ParseRepositoryURI(destinationURI)
	if !ok {
		return ""
	}
	if s.PromoteSource(environmentAccount, destination) == destination && s.Tag == "" && len(s.PromoteExtraRegions(destinationURI)) == 0 {
		return "nothing to promote: the source is the destination"
	}
	return ""
}

// PromoteRegionURI is the repository of the destination's name in region of the
// destination's account, as <account>.dkr.ecr.<region>.amazonaws.com/<name>. It
// is false when destinationURI does not parse.
func PromoteRegionURI(destinationURI, region string) (string, bool) {
	destination, ok := ParseRepositoryURI(destinationURI)
	if !ok {
		return "", false
	}
	return destination.Account + ".dkr.ecr." + region + ".amazonaws.com/" + destination.Name, true
}

// PromoteExtraRegions lists the regions of to_regions other than the
// destination's own region, sorted; nil when there are none.
func (s Step) PromoteExtraRegions(destinationURI string) []string {
	destination, ok := ParseRepositoryURI(destinationURI)
	if !ok {
		return nil
	}
	var regions []string
	for _, region := range s.ToRegions {
		if region != destination.Region {
			regions = append(regions, region)
		}
	}
	sort.Strings(regions)
	return regions
}

// PromoteLocks lists the lock resources of a filled-in ecr-promote step: the
// version tag and the extra tag in the destination repository, each in its
// account and region, then the same for each extra region of to_regions. The
// primary region comes first. Another run that writes the same tag waits for
// this one.
func (s Step) PromoteLocks(destinationURI, version string) []string {
	destination, ok := ParseRepositoryURI(destinationURI)
	if !ok || s.Use != "ecr-promote" {
		return nil
	}
	tags := []string{version}
	if s.Tag != "" && s.Tag != version {
		tags = append(tags, s.Tag)
	}
	regions := append([]string{destination.Region}, s.PromoteExtraRegions(destinationURI)...)
	var locks []string
	for _, region := range regions {
		for _, tag := range tags {
			locks = append(locks, "ecr:"+destination.Account+":"+region+":"+destination.Name+":"+tag)
		}
	}
	return locks
}

// MaxMatches is the number of matching log lines a log-check step allows: max, or 0.
func (s Step) MaxMatches() int {
	number, _ := strconv.Atoi(s.Max)
	return number
}

// DefaultOriginTimeout and MaxOriginTimeout bound a cf-origin step: the wait
// until CloudFront has deployed the change.
const (
	DefaultOriginTimeout = 20 * time.Minute
	MaxOriginTimeout     = time.Hour
)

// EffectiveOriginTimeout is timeout or the default of a cf-origin step.
func (s Step) EffectiveOriginTimeout() time.Duration {
	if s.Timeout == 0 {
		return DefaultOriginTimeout
	}
	return s.Timeout
}

// DefaultBehaviour is the value of behaviour that names the default cache
// behaviour of a distribution.
const DefaultBehaviour = "default"

const (
	maxBehaviourLength = 255 // CloudFront's limit for a path pattern
	maxOriginIDLength  = 128 // CloudFront's limit for an origin id
)

// BehaviourProblem is "" when value is "default" or can be the path pattern of
// a cache behaviour: at most 255 characters, no spaces or control characters.
func BehaviourProblem(value string) string {
	if value == "" || len(value) > maxBehaviourLength || strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return fmt.Sprintf("behaviour %q is invalid: use default or the path pattern of a behaviour (at most %d characters, no spaces)", value, maxBehaviourLength)
	}
	return ""
}

// OriginIDProblem is "" when value can be the id of an origin: 1 to 128
// characters, no spaces or control characters.
func OriginIDProblem(value string) string {
	if value == "" || len(value) > maxOriginIDLength || strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return fmt.Sprintf("origin %q is invalid: use the id of an origin of the distribution (at most %d characters, no spaces)", value, maxOriginIDLength)
	}
	return ""
}

// DistributionLock is the lock resource of the distribution a cf-origin step
// (or its restore) changes; "" for any other step. Another run that switches an
// origin of the same distribution waits for this one.
func (s Step) DistributionLock() string {
	if s.Use != "cf-origin" && s.Use != "restore-cf-origin" {
		return ""
	}
	account, ok := DistributionAccount(s.Distribution)
	id, _ := DistributionID(s.Distribution)
	if !ok {
		return ""
	}
	return "cloudfront:" + account + ":" + id
}
