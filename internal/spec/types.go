// Package spec defines the yumdrake YAML model (environments, services and
// jobs) and parses it strictly. It is pure: no I/O, no database, no network.
// Parsing checks shape only; checks that need another file live elsewhere.
package spec

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// All model types below are stored as JSON by later tasks: field names are
// fixed by snake_case json tags, and time.Duration values stay nanosecond integers.

// Problem is one thing wrong with a file, positioned at a 1-based line.
// Line is 0 when the problem is about the whole file.
type Problem struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Message string `json:"message"`
	// OtherJob is set on a problem that depends on another job of the repository
	// (a job that is missing, a cycle, versions or inputs that do not fit): it
	// can go away when that job changes, without this file changing.
	OtherJob bool `json:"other_job,omitempty"`
	// Warning marks a note that does not stop anything: a job with only
	// warnings is as runnable as one with none, and a sync with only warnings
	// is a good sync.
	Warning bool `json:"warning,omitempty"`
	// step names the step of a steps file the problem is about, when it is
	// known; an include reports it as part of the message.
	step string
}

// Problems is a list of problems; it also implements error.
type Problems []Problem

// WithoutWarnings returns the problems that are not warnings.
func (p Problems) WithoutWarnings() Problems {
	var problems Problems
	for _, problem := range p {
		if !problem.Warning {
			problems = append(problems, problem)
		}
	}
	return problems
}

// Error renders one "file:line: message" per line.
func (p Problems) Error() string {
	lines := make([]string, len(p))
	for i, problem := range p {
		if problem.Line > 0 {
			lines[i] = fmt.Sprintf("%s:%d: %s", problem.File, problem.Line, problem.Message)
		} else {
			lines[i] = fmt.Sprintf("%s: %s", problem.File, problem.Message)
		}
	}
	return strings.Join(lines, "\n")
}

// Sorted returns a copy ordered by file, then line, then message.
func (p Problems) Sorted() Problems {
	sorted := append(Problems(nil), p...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Message < b.Message
	})
	return sorted
}

type Environment struct {
	Name       string `json:"name"`
	Label      string `json:"label"`
	AWSAccount string `json:"aws_account"`
	// ConfigFallback is nil when the inventory omits it; inventory snapshots
	// written before the field existed also decode to nil.
	ConfigFallback *bool `json:"config_fallback,omitempty"`
	Line           int   `json:"line"`
}

// UsesConfigFallback says whether a run may read the dev config branch when
// the version has no branch of its own. Unset, it is on for the "dev" label
// only, which is how every environment behaved before the field existed.
func (e Environment) UsesConfigFallback() bool {
	if e.ConfigFallback == nil {
		return e.Label == "dev"
	}
	return *e.ConfigFallback
}

type EnvFile struct {
	Name        string `json:"name"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Line        int    `json:"line"`
}

type Toml struct {
	Name        string `json:"name"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	// SourceAccount is the account whose role reads Source; "" means the
	// environment's own account.
	SourceAccount string `json:"source_account,omitempty"`
	Line          int    `json:"line"`
}

type VersionRule struct {
	Pattern string `json:"pattern"`
	Sort    string `json:"sort"`
	Limit   int    `json:"limit"`
	// From lists versions from an S3 location instead of an ECR repository:
	// s3://<bucket>/<key template> with {version} once and optionally {service}.
	From string `json:"from,omitempty"`
	// Account is the account whose discovery credential lists From; "" means the
	// environment's own account.
	Account string `json:"account,omitempty"`
}

// GitHubRepo returns "owner/name" when From is github://owner/name: the
// versions are then the branches of that repository.
func (v VersionRule) GitHubRepo() (string, bool) {
	repo, ok := strings.CutPrefix(v.From, GitHubScheme)
	return repo, ok
}

// ServiceEnv is one environment block of a service file. ECSService and
// ECRRepository come as a pair: both set (an ECS service) or both empty (a
// service that only owns files, workspaces and vars).
type ServiceEnv struct {
	ECSService    string            `json:"ecs_service"`
	ECRRepository string            `json:"ecr_repository"`
	Vars          map[string]string `json:"vars,omitempty"`
	// EC2 and ASG name EC2 instances and Auto Scaling groups by tags, for the
	// ec2-action and asg-action steps; nil when the environment has none.
	EC2 *TagSelector `json:"ec2,omitempty"`
	ASG *TagSelector `json:"asg,omitempty"`
	// RDS names RDS databases (standalone instances and DB clusters) by tags,
	// for the rds-action step; nil when the environment has none.
	RDS *TagSelector `json:"rds,omitempty"`
	// Lambda names the function the lambda-deploy and lambda-invoke steps act
	// on; nil when the environment has none.
	Lambda *LambdaBlock `json:"lambda,omitempty"`
	// Logs names the log group the log-check step reads; nil means the log
	// groups of the ECS service's task definition.
	Logs *LogsBlock `json:"logs,omitempty"`
	// Events names EventBridge rules by tags (and optionally a bus), for the
	// events-rule step; nil when the environment has none.
	Events *TagSelector `json:"events,omitempty"`
	// Health is the address a verify step with health: true checks; nil when
	// the environment has none.
	Health *HealthBlock `json:"health,omitempty"`
	// CloudWatchDashboards name the CloudWatch dashboards, in the environment's
	// own account, that get a vertical annotation for each deploy and restore
	// of the service; nil when there are none.
	CloudWatchDashboards []string  `json:"cloudwatch_dashboards,omitempty"`
	EnvFiles             []EnvFile `json:"env_files"`
	Tomls                []Toml    `json:"tomls"`
	Line                 int       `json:"line"`
}

// HealthBlock is the health address of a service in one environment: what a
// verify step with health: true asks. URL may use placeholders, as the url of a
// verify step does; ExpectStatus 0 means 200 and ExpectText "" means no text is
// looked for.
type HealthBlock struct {
	URL          string `json:"url"`
	ExpectStatus int    `json:"expect_status,omitempty"`
	ExpectText   string `json:"expect_text,omitempty"`
	Line         int    `json:"line,omitempty"`
}

// TagSelector finds AWS resources by tags in one region of the environment's
// account. Every tag must match.
type TagSelector struct {
	Region string            `json:"region"`
	Tags   map[string]string `json:"tags"`
	// Bus is the EventBridge event bus of an events block; "" means the default
	// bus. The ec2 and asg blocks have none.
	Bus  string `json:"bus,omitempty"`
	Line int    `json:"line,omitempty"`
}

// DefaultEventBus is the bus an events block without a bus field uses.
const DefaultEventBus = "default"

// BusName is the event bus the selector looks rules up on.
func (s TagSelector) BusName() string {
	if s.Bus == "" {
		return DefaultEventBus
	}
	return s.Bus
}

// LockResource is the name a run locks for this selector: kind ("ec2",
// "asg" or "rds"), account, region and the tags sorted by key. Backslash, comma and
// equals sign inside keys and values are escaped so two different selectors
// never give the same text.
func (s TagSelector) LockResource(kind, account string) string {
	keys := make([]string, 0, len(s.Tags))
	for key := range s.Tags {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	escape := strings.NewReplacer(`\`, `\\`, ",", `\,`, "=", `\=`)
	pairs := make([]string, len(keys))
	for i, key := range keys {
		pairs[i] = escape.Replace(key) + "=" + escape.Replace(s.Tags[key])
	}
	if kind == "events" {
		// The same tags on another bus select other rules.
		return kind + ":" + account + ":" + s.Region + ":" + escape.Replace(s.BusName()) + ":" + strings.Join(pairs, ",")
	}
	return kind + ":" + account + ":" + s.Region + ":" + strings.Join(pairs, ",")
}

// LambdaBlock names the Lambda functions of a service in an environment, in
// the environment's own account: one with function, or several with functions
// (exactly one of the two is set; see Names and Multi).
type LambdaBlock struct {
	Function string `json:"function,omitempty"`
	// Functions are the names of a service with several functions, in the
	// order written; nil for a block with function.
	Functions []string `json:"functions,omitempty"`
	Region    string   `json:"region"`
	Line      int      `json:"line,omitempty"`
}

// LockResource is the name a run locks for the one function of a block with
// function: account, region and function name. See LockResourceOf.
func (b LambdaBlock) LockResource(account string) string {
	return b.LockResourceOf(account, b.Function)
}

// LogsBlock names a CloudWatch log group and its region, in the environment's
// own account.
type LogsBlock struct {
	Group  string `json:"group"`
	Region string `json:"region"`
	Line   int    `json:"line,omitempty"`
}

// HasLambda says whether the environment names a Lambda function.
func (e ServiceEnv) HasLambda() bool { return e.Lambda != nil }

// HasEC2 says whether the environment names EC2 instances.
func (e ServiceEnv) HasEC2() bool { return e.EC2 != nil }

// HasRDS says whether the environment names RDS databases.
func (e ServiceEnv) HasRDS() bool { return e.RDS != nil }

// HasEvents says whether the environment names EventBridge rules.
func (e ServiceEnv) HasEvents() bool { return e.Events != nil }

// HasHealth says whether the environment has a health address.
func (e ServiceEnv) HasHealth() bool { return e.Health != nil }

// HasASG says whether the environment names Auto Scaling groups.
func (e ServiceEnv) HasASG() bool { return e.ASG != nil }

// HasLogs says whether the environment names a CloudWatch log group.
func (e ServiceEnv) HasLogs() bool { return e.Logs != nil }

// HasECS says whether the environment has an ECS service to deploy to.
func (e ServiceEnv) HasECS() bool { return e.ECSService != "" }

type Service struct {
	File         string                `json:"file"`
	Name         string                `json:"name"`
	Versions     VersionRule           `json:"versions"`
	Environments map[string]ServiceEnv `json:"environments"`
	Line         int                   `json:"line"` // line of the name field
}

// Need is a dependency of a step. Scope is "step" or "service".
type Need struct {
	Step  string `json:"step"`
	Scope string `json:"scope"`
	Line  int    `json:"line"` // line of the needs item
}

type Step struct {
	Name        string        `json:"name"`
	Use         string        `json:"use"`
	Group       string        `json:"group"`
	MaxParallel int           `json:"max_parallel"` // 0 means not set
	Timeout     time.Duration `json:"timeout"`      // 0 means not set
	// Shell is the command text of an ssm-command step; MaxConcurrency is how
	// many instances run it at once (0 means not set).
	Shell          string `json:"shell,omitempty"`
	MaxConcurrency int    `json:"max_concurrency,omitempty"`
	// StableFor is how long a verify step needs the service healthy; 0 means not set.
	StableFor time.Duration `json:"stable_for,omitempty"`
	// Count is the fallback task count of an ecs-resume step, or the number of
	// instances an asg-action start gives an empty group with nothing recorded;
	// 0 means not set.
	Count int    `json:"count,omitempty"`
	Needs []Need `json:"needs"`
	Line  int    `json:"line"` // for a step that came from an include: the include's line in the job file
	// Include says which include the step came from; nil for a step written in
	// the job file. It is kept for display only: nothing downstream reads it.
	Include *StepInclude `json:"include,omitempty"`
	// When is the text of a condition, as written: the step runs for a service
	// only when it holds in the run's environment. "" means always.
	When string `json:"when,omitempty"`
	// OnFailure marks a step of the job's on_failure block: it is planned with
	// the run but runs only after the run has failed.
	OnFailure bool `json:"on_failure,omitempty"`
	// OnSuccess marks a step of the job's on_success block: it runs only when
	// every ordinary step succeeded. Always marks a step of the always block: it
	// runs whatever the outcome, after the steps above. A step carries at most
	// one of the three marks; Phase says which.
	OnSuccess bool `json:"on_success,omitempty"`
	Always    bool `json:"always,omitempty"`

	// s3-action. From and To are an S3 location or a workspace path depending
	// on Do; see StepFields.
	Do          string `json:"do,omitempty"`
	From        string `json:"from,omitempty"`
	FromAccount string `json:"from_account,omitempty"`
	To          string `json:"to,omitempty"`
	ToAccount   string `json:"to_account,omitempty"`
	Target      string `json:"target,omitempty"`
	Account     string `json:"account,omitempty"`
	MaxObjects  int    `json:"max_objects,omitempty"` // 0 means not set

	// lambda-deploy: the alias to point at the new version ("" means none);
	// From is the s3:// object or workspace path (shared with s3-action).
	Alias string `json:"alias,omitempty"`
	// lambda-invoke: the JSON text sent ("" means {}), and the alias or
	// version number called ("" means the unpublished code). lambda-check
	// reads the metrics of Qualifier ("" means the whole function).
	Payload   string `json:"payload,omitempty"`
	Qualifier string `json:"qualifier,omitempty"`
	// Lambda holds the fields of lambda-alias, lambda-shift and lambda-check,
	// and the function selector of lambda-invoke; see LambdaStep.
	Lambda *LambdaStep `json:"lambda,omitempty"`

	// asg-action with do: set: a whole number written out, or text with
	// placeholders that must fill in to one; "" means not set.
	Min     string `json:"min,omitempty"`
	Max     string `json:"max,omitempty"`
	Desired string `json:"desired,omitempty"`

	// ecr-promote: From (shared with s3-action) is the source repository name,
	// FromAccount and FromRegion say where it is, and Tag is an extra tag to put
	// on the promoted image besides the version.
	FromRegion string `json:"from_region,omitempty"`
	Tag        string `json:"tag,omitempty"`
	// ecr-promote: ToRegions are more regions of the destination account the
	// image is copied to, besides the region of the service's ecr_repository,
	// into a repository of the same name (literal regions, sorted, no
	// duplicates, the primary region left out). Scan is the scan gate; nil
	// means none.
	ToRegions []string  `json:"to_regions,omitempty"`
	Scan      *ScanGate `json:"scan,omitempty"`
	// SignedBy (ecr-promote) asks for ECR's managed-signing record of the
	// source digest; nil means no signing check at all.
	SignedBy *SignedBy `json:"signed_by,omitempty"`

	// git-checkout: Repo is a literal owner/name, Ref a branch or tag name that
	// may use placeholders, and To (shared with s3-action) the workspace folder
	// the repository's files land in.
	Repo string `json:"repo,omitempty"`
	Ref  string `json:"ref,omitempty"`
	// FallbackRef (git-checkout) is the branch or tag checked out when the
	// repository has no Ref; "" means a missing Ref fails the plan.
	FallbackRef string `json:"fallback_ref,omitempty"`

	// github-workflow: Repo (shared with git-checkout) is a literal owner/name,
	// Workflow the file name of the workflow, Ref (shared) the optional branch
	// or tag it runs at, and Inputs the workflow's inputs, each value with
	// placeholders.
	Workflow string            `json:"workflow,omitempty"`
	Inputs   map[string]string `json:"inputs,omitempty"`

	// TerraDuckTel holds the fields of the terraducktel-* steps; nil otherwise.
	TerraDuckTel *TerraDuckTelStep `json:"terraducktel,omitempty"`

	// Helm holds the fields of the helm-* steps; nil otherwise.
	Helm *HelmStep `json:"helm,omitempty"`

	// K8s holds the fields of the k8s-* steps; nil otherwise.
	K8s *K8sStep `json:"k8s,omitempty"`
	// EKS holds the fields of the eks-* steps; nil otherwise.
	EKS *EKSStep `json:"eks,omitempty"`

	// run-job: Job is the id of the job whose run it starts. Versions is "same"
	// (each group of that job gets the version of the group of this job with
	// the same id) or "" with GroupVersions, which maps each group of that job
	// to the text of its version. Inputs (shared with github-workflow) are the
	// values of that job's inputs. The step has no Group: it makes one leg.
	Job           string            `json:"job,omitempty"`
	Versions      string            `json:"versions,omitempty"`
	GroupVersions map[string]string `json:"group_versions,omitempty"`

	// ecs-run-task: Command is the list of arguments the task runs, each item
	// with placeholders; Container names the container to override ("" means
	// the only essential container).
	Command   []string `json:"command,omitempty"`
	Container string   `json:"container,omitempty"`
	// Entrypoint replaces the container's entrypoint when set; it is written
	// out in the job file and takes no placeholders.
	Entrypoint []string `json:"entrypoint,omitempty"`

	// ecs-deploy: Strategy is the deployment strategy the step expects the
	// service to be configured with: "" (follow whatever the service has),
	// StrategyRolling or StrategyBlueGreen. Written out, no placeholders. The
	// step never sets the strategy; Terraform (or whoever owns the service) does.
	Strategy string `json:"strategy,omitempty"`

	// run-code
	// RunIn names the run location (accounts.yaml) the task starts in; ""
	// means the runner's own account. Written out, no placeholders.
	RunIn                 string            `json:"run_in,omitempty"`
	Image                 string            `json:"image,omitempty"`
	Code                  string            `json:"code,omitempty"`
	Path                  string            `json:"path,omitempty"`
	Keep                  []string          `json:"keep,omitempty"`
	Env                   map[string]string `json:"env,omitempty"`
	Secrets               map[string]string `json:"secrets,omitempty"` // env var name -> secret name
	CPU                   int               `json:"cpu,omitempty"`     // 0 means not set
	Memory                int               `json:"memory,omitempty"`  // 0 means not set
	RetriesOnInterruption *int              `json:"retries_on_interruption,omitempty"`
	Cache                 *bool             `json:"cache,omitempty"`
	// Outputs names the values the code writes to the file YUMDRAKE_OUTPUTS;
	// later steps read them as {steps.<step>.<name>}.
	Outputs []string `json:"outputs,omitempty"`

	// terragrunt-plan and terragrunt-apply. From (shared) is the workspace
	// folder a git-checkout step wrote; Path (shared) is the unit, or with All
	// the folder of units, inside it; RunIn, Image, CPU, Memory and Outputs
	// (terragrunt-apply only) are shared with run-code. All runs every unit
	// under Path (`terragrunt run --all`); AllowDestroy lets an apply go ahead
	// when the plan deletes something; Expect ("no-changes", terragrunt-plan
	// only) fails the leg on any change.
	All          *bool  `json:"all,omitempty"`
	AllowDestroy *bool  `json:"allow_destroy,omitempty"`
	Expect       string `json:"expect,omitempty"`

	// s3-publish (From, To and ToAccount are shared with s3-action)
	Delete       *bool              `json:"delete,omitempty"`
	Last         []string           `json:"last,omitempty"`
	CacheControl []CacheControlRule `json:"cache_control,omitempty"`
	AllowShrink  *bool              `json:"allow_shrink,omitempty"`
	ReplaceAll   *bool              `json:"replace_all,omitempty"`

	// cf-invalidation: exactly one of Distribution and Distributions is set;
	// Paths applies to every distribution.
	Distribution  string   `json:"distribution,omitempty"`
	Distributions []string `json:"distributions,omitempty"`
	Paths         []string `json:"paths,omitempty"`

	// cf-origin (Distribution is shared with cf-invalidation): the behaviour
	// whose target origin is switched, "default" or an exact path pattern, and
	// the id of the origin it is switched to.
	Behaviour string `json:"behaviour,omitempty"`
	Origin    string `json:"origin,omitempty"`

	// route53-record (and its restore): the hosted zone, the account it is in
	// ("" is the environment's account), the record's name and type ("" is A),
	// and either the weights of a weighted set (set identifier -> integer or
	// placeholder) or the target of a simple alias record.
	Zone        string            `json:"zone,omitempty"`
	ZoneAccount string            `json:"zone_account,omitempty"`
	Record      string            `json:"record,omitempty"`
	RecordType  string            `json:"type,omitempty"`
	Weights     map[string]string `json:"weights,omitempty"`
	AliasTarget *AliasTarget      `json:"alias_target,omitempty"`

	// slack-message: Channel starts with #; Text may use placeholders.
	Channel string `json:"channel,omitempty"`
	Text    string `json:"text,omitempty"`

	// log-check: Pattern is a CloudWatch Logs filter pattern (placeholders
	// allowed), Watch how long the log is watched. The number of matching lines
	// allowed is Max (a whole number written out; "" means 0).
	Pattern string        `json:"pattern,omitempty"`
	Watch   time.Duration `json:"watch,omitempty"`

	// Retry says the step may be tried again after a leg fails; nil means once.
	Retry *Retry `json:"retry,omitempty"`

	// Batch says the step rolls out in waves of Batch.Size legs with Batch.Wait
	// between them; nil means all at once (as far as max_parallel allows).
	Batch *Batch `json:"batch,omitempty"`

	// AllowFailure says a leg of the step that fails (after its tries) does not
	// fail the run. It is read as a literal boolean only.
	AllowFailure bool `json:"allow_failure,omitempty"`

	// verify with a URL, or with Health: the URL, status and text come from
	// the service's health block (see WithHealth).
	Health       bool   `json:"health,omitempty"`
	URL          string `json:"url,omitempty"`
	ExpectStatus int    `json:"expect_status,omitempty"` // 0 means 200
	ExpectText   string `json:"expect_text,omitempty"`

	// http-request: Method as written (capitals), Headers by name with
	// placeholders in the values, Body as JSON text with placeholders ("" means
	// no body). URL, ExpectStatus, ExpectText, Secrets and Timeout are reused.
	Method  string            `json:"method,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`

	// Approvers is who may decide the step's approval: the approval step's
	// from, or the approve field of an action in ApproveSteps; nil otherwise.
	Approvers *Approvers `json:"approvers,omitempty"`
	// approval: Required is how many distinct people must approve (0 means 1),
	// Expires how long the request waits (0 means DefaultApprovalExpires).
	Required int           `json:"required,omitempty"`
	Expires  time.Duration `json:"expires,omitempty"`
}

// Retry is a step's permission to be tried again: Attempts is the total number
// of tries and Wait the pause before each new one.
type Retry struct {
	Attempts int           `json:"attempts"`
	Wait     time.Duration `json:"wait"`
}

// Limits of retry.
const (
	MinRetryAttempts = 2
	MaxRetryAttempts = 5
	MaxRetryWait     = 10 * time.Minute
	DefaultRetryWait = 10 * time.Second
	// MaxSlackMessageText is the longest text of a slack-message step, in characters.
	MaxSlackMessageText = 2000
)

// CacheControlRule sets the Cache-Control header of the published files whose
// path matches Match.
type CacheControlRule struct {
	Match string `json:"match"`
	Value string `json:"value"`
}

// Group is a named list of services; Job.Groups keeps file order.
type Group struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Services []string `json:"services"`
	Line     int      `json:"line"`
}

// ApprovalSlackNone is the approval.slack value that sends approval messages nowhere.
const ApprovalSlackNone = "none"

type Approval struct {
	Labels  []string      `json:"labels"`
	Expires time.Duration `json:"expires"`
	// Slack is where approval messages go: "" when the file does not say (they
	// follow notify.slack), ApprovalSlackNone, or a channel starting with #.
	Slack string `json:"slack"`
	Line  int    `json:"line"` // line of approval.when.labels
	// From narrows who may approve, per label of approval.when; nil means
	// anyone with the approve grant (see ApprovalFrom).
	From []ApprovalFrom `json:"from,omitempty"`
}

// Limits of a job's folder path.
const (
	MaxFolderDepth      = 8
	MaxFolderNameLength = 64
)

type Job struct {
	File  string `json:"file"`
	ID    string `json:"id"`
	Title string `json:"title"`
	// Folder is the job's place in the folder tree: names joined with "/".
	Folder     string    `json:"folder"`
	Labels     []string  `json:"labels"`
	LabelsLine int       `json:"labels_line"` // line of environment.labels
	Groups     []Group   `json:"groups"`
	Approval   *Approval `json:"approval"`
	// Requires lists the runs that must have succeeded before a run of this
	// job may start (see Requirement).
	Requires     []Requirement `json:"requires,omitempty"`
	SlackChannel string        `json:"slack_channel"`
	// NotifyOn lists the events notify sends (see NotifyEvents); nil means all.
	NotifyOn []string `json:"notify_on,omitempty"`
	// Webhook is where the events are also sent as JSON; nil when there is none.
	Webhook *Webhook `json:"webhook,omitempty"`
	// Coralogix is where a version tag is created for each service a run
	// deploys or restores; nil when there is none. notify.on does not filter it.
	Coralogix *Coralogix `json:"coralogix,omitempty"`
	// Grafana is where an annotation is created for each service a run
	// deploys or restores; nil when there is none. notify.on does not filter it.
	Grafana *Grafana `json:"grafana,omitempty"`
	// Datadog is where a change event is posted for each service a run
	// deploys or restores; nil when there is none. notify.on does not filter it.
	Datadog *Datadog `json:"datadog,omitempty"`
	// Inputs are the questions the person starting a run answers, in file order.
	Inputs []Input `json:"inputs"`
	// InputsTitle is the heading of the questions on the Run form; "" for the form's own heading.
	InputsTitle string `json:"inputs_title,omitempty"`
	// Triggers start runs without a person pressing Run; see Trigger.
	Triggers []Trigger `json:"triggers"`
	Steps    []Step    `json:"steps"`
	// OnFailure says what happens after a run of the job fails; nil for a job
	// without the block (and for a job stored before it existed).
	OnFailure *OnFailure `json:"on_failure,omitempty"`
	// OnSuccess and Always are steps that run after a run whose steps all
	// succeeded, and after every run that was not cancelled; nil for a job
	// without the block.
	OnSuccess *StepBlock `json:"on_success,omitempty"`
	Always    *StepBlock `json:"always,omitempty"`
	// Includes lists the steps files the job included, as paths relative to the
	// repository root, cleaned, in order of first use.
	Includes []string `json:"includes,omitempty"`
}

// OnFailure is the job's on_failure block: ordinary steps that run once a run
// has failed, and whether Yumdrake then restores what the run changed.
type OnFailure struct {
	Steps   []Step `json:"steps"`
	Restore bool   `json:"restore"`
	Line    int    `json:"line,omitempty"`
}

// StepBlock is a job block that only lists steps: on_success and always.
type StepBlock struct {
	Steps []Step `json:"steps"`
	Line  int    `json:"line,omitempty"`
}

// The phases of a job's steps. Ordinary steps are PhaseRun; the other three are
// planned with the run but held back until the run has finished its ordinary
// steps. After them: on_failure or on_success by how the run went, then always.
const (
	PhaseRun       = "run"
	PhaseOnFailure = "on_failure"
	PhaseOnSuccess = "on_success"
	PhaseAlways    = "always"
)

// Phase says which block the step belongs to: PhaseRun for an ordinary step.
func (s Step) Phase() string {
	switch {
	case s.OnFailure:
		return PhaseOnFailure
	case s.OnSuccess:
		return PhaseOnSuccess
	case s.Always:
		return PhaseAlways
	}
	return PhaseRun
}

// MaxStepsPerBlock is how many steps on_failure, on_success and always may each hold.
const MaxStepsPerBlock = 10

// MaxOnFailureSteps is how many steps on_failure may hold.
const MaxOnFailureSteps = MaxStepsPerBlock

// The values of an ecs-deploy step's strategy.
const (
	StrategyRolling   = "rolling"
	StrategyBlueGreen = "blue-green"
)

// OnFailureForbiddenActions are the actions the blocks after the run refuse
// (on_failure, on_success and always): the ones that deploy a version. Undoing
// a deploy is what restore is for.
var OnFailureForbiddenActions = []string{"copy-config", "ecs-deploy", "lambda-deploy", ActionLambdaAlias, ActionLambdaShift, "s3-publish", "ecr-promote", "approval"}

// AllSteps lists the steps of the job followed by the steps of its on_failure,
// on_success and always blocks: every step a run may have a leg for. Names are
// unique across all of them.
func (j Job) AllSteps() []Step {
	failure, success, always := j.FailureSteps(), j.StepsOfPhase(PhaseOnSuccess), j.StepsOfPhase(PhaseAlways)
	if len(failure)+len(success)+len(always) == 0 {
		return j.Steps
	}
	all := make([]Step, 0, len(j.Steps)+len(failure)+len(success)+len(always))
	all = append(all, j.Steps...)
	all = append(all, failure...)
	all = append(all, success...)
	return append(all, always...)
}

// StepsOfPhase lists the steps of one block: the ordinary steps for PhaseRun.
func (j Job) StepsOfPhase(phase string) []Step {
	switch phase {
	case PhaseRun:
		return j.Steps
	case PhaseOnFailure:
		return j.FailureSteps()
	case PhaseOnSuccess:
		if j.OnSuccess != nil {
			return j.OnSuccess.Steps
		}
	case PhaseAlways:
		if j.Always != nil {
			return j.Always.Steps
		}
	}
	return nil
}

// FailureSteps lists the steps of the on_failure block.
func (j Job) FailureSteps() []Step {
	if j.OnFailure == nil {
		return nil
	}
	return j.OnFailure.Steps
}

// RestoresOnFailure says whether the job asks for an automatic restore after a
// failed run.
func (j Job) RestoresOnFailure() bool { return j.OnFailure != nil && j.OnFailure.Restore }

// StepInclude records where a step of an expanded job came from.
type StepInclude struct {
	File string `json:"file"` // the include's path as written in the job file
	As   string `json:"as"`   // the include's `as`
	Step string `json:"step"` // the step's name inside the steps file
}

// AliasTarget is where a route53-record step points a simple alias record.
// EvaluateTargetHealth nil keeps what the record has.
type AliasTarget struct {
	Name                 string `json:"name"`
	Zone                 string `json:"zone"`
	EvaluateTargetHealth *bool  `json:"evaluate_target_health,omitempty"`
}

// Batch is a step's rollout in waves: Size legs per wave, and Wait the pause
// after a wave has fully succeeded before the next may start.
type Batch struct {
	Size int           `json:"size"`
	Wait time.Duration `json:"wait"`
}

// The limits of a batch (the spec package checks them when files are read).
const (
	MinBatchSize = 1
	MaxBatchSize = 100
	MaxBatchWait = time.Hour
)
