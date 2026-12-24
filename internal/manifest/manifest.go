// Package manifest defines the deployment manifest a plan pins, its identity
// hash and the env-file key diff. It is pure: no I/O, no logging.
package manifest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"
)

// Manifest is everything a plan resolved and pinned for one deployment.
type Manifest struct {
	ID              string    `json:"id"` // sha256 hex over the pinned inputs; see Identity
	RunID           int64     `json:"run_id"`
	Environment     string    `json:"environment"`
	Label           string    `json:"label"`
	AWSAccount      string    `json:"aws_account"`
	InventoryCommit string    `json:"inventory_commit"`
	JobCommit       string    `json:"job_commit"`
	RestoreOf       int64     `json:"restore_of,omitempty"` // source run id of a restore run; 0 for a deploy
	Services        []Service `json:"services"`             // sorted by name
	Checks          []Check   `json:"checks"`
	// Children are the plans of the jobs the run's run-job steps start, resolved
	// with this plan and pinned by its identity: the run a leg starts is made
	// from them, never planned again.
	Children []ChildPlan `json:"children,omitempty"`
}

// ChildPlan is the plan of one job started by a run-job step of the run.
type ChildPlan struct {
	Step     string   `json:"step"`
	Job      string   `json:"job"`
	Manifest Manifest `json:"manifest"`
}

// Child finds the plan of the job the named run-job step starts.
func (m Manifest) Child(step string) (ChildPlan, bool) {
	for _, child := range m.Children {
		if child.Step == step {
			return child, true
		}
	}
	return ChildPlan{}, false
}

// Service is one service to deploy with the config it carries.
type Service struct {
	Name                   string `json:"name"`
	Group                  string `json:"group"`
	Version                string `json:"version"`
	ImageDigest            string `json:"image_digest"`
	ECSService             string `json:"ecs_service"`
	ECRRepository          string `json:"ecr_repository"`
	PreviousTaskDefinition string `json:"previous_task_definition"`         // full ARN with revision
	PreviousVersion        string `json:"previous_version"`                 // "" if unknown
	TargetTaskDefinition   string `json:"target_task_definition,omitempty"` // restore only: exact task definition ARN to put the service on; "" for a deploy
	// DeployStrategy is the strategy the group's ecs-deploy steps ask for
	// (spec.StrategyRolling or spec.StrategyBlueGreen); "" when they ask for
	// none and the leg follows whatever the service is configured with. The
	// plan has checked that the service is configured with it, and the leg
	// checks again before it updates the service.
	DeployStrategy string       `json:"deploy_strategy,omitempty"`
	Config         []ConfigItem `json:"config"` // env files then TOMLs, in inventory order

	// What the plan saw of a service that an ecs-shutdown or ecs-resume step
	// covers. Informational only: none of it is part of Identity, so a count that
	// changes between plan and run does not invalidate an approval (the steps
	// read the live state again).
	DesiredCount *int32       `json:"desired_count,omitempty"`
	RunningCount *int32       `json:"running_count,omitempty"`
	Scaling      *ScalingInfo `json:"scaling,omitempty"`
	// SavedState is the decoded yumdrake:resume tag, when the service has one.
	SavedState *SavedState `json:"saved_state,omitempty"`

	// Steps is what the plan resolved for the steps of the service's group that
	// use the generic actions (s3-action, run-code, s3-publish, cf-invalidation,
	// verify with a url): placeholders filled in, accounts named, inputs pinned.
	// It is part of Identity, because an approver approves these values; it is
	// empty, and so absent, for a service no such step covers.
	Steps []StepPlan `json:"steps,omitempty"`
}

// PlannedRetry is a step's retry rule: the total number of tries and the wait
// before each new one (nanoseconds, like every duration in the plan).
type PlannedRetry struct {
	Attempts int           `json:"attempts"`
	Wait     time.Duration `json:"wait"`
}

// PlannedBatch is a step's rollout in waves: the legs per wave and the wait
// after a wave fully succeeded (nanoseconds, like every duration in the plan).
type PlannedBatch struct {
	Size int           `json:"size"`
	Wait time.Duration `json:"wait"`
}

// PlannedSecret is one secret a run-code step uses: the environment variable
// it is given as, the name job files use and the ARN the plan pinned.
type PlannedSecret struct {
	Env  string `json:"env"`
	Name string `json:"name"`
	ARN  string `json:"arn"`
}

// StepPlan is one step of a service's group as the plan resolved it. Only the
// fields the step's action takes are set. Accounts and regions are the
// effective ones: a field the job left out is filled with the environment's
// account.
type StepPlan struct {
	Name string `json:"name"`
	Use  string `json:"use"`
	Do   string `json:"do,omitempty"`
	// OnFailure marks a step of the job's on_failure block: it runs only after
	// the run has failed. It is part of the plan an approver reads.
	OnFailure bool `json:"on_failure,omitempty"`
	// Phase is the block of the job the step belongs to when it runs after the
	// run's ordinary steps: "on_failure", "on_success" or "always"; empty for an
	// ordinary step. Like OnFailure it is part of the plan an approver reads.
	Phase string `json:"phase,omitempty"`

	From        string `json:"from,omitempty"`
	FromAccount string `json:"from_account,omitempty"`
	To          string `json:"to,omitempty"`
	ToAccount   string `json:"to_account,omitempty"`
	Target      string `json:"target,omitempty"`
	Account     string `json:"account,omitempty"`
	MaxObjects  int    `json:"max_objects,omitempty"`

	Image      string            `json:"image,omitempty"`
	CodeSHA256 string            `json:"code_sha256,omitempty"`
	Path       string            `json:"path,omitempty"`
	Keep       []string          `json:"keep,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	// ssm-command: the script text, how many instances run it at once and the
	// timeout the plan pinned, so the approver's numbers are the executor's.
	Shell          string        `json:"shell,omitempty"`
	MaxConcurrency int           `json:"max_concurrency,omitempty"`
	CommandTimeout time.Duration `json:"command_timeout,omitempty"`
	// Secrets are the secrets the code gets as environment variables, pinned
	// to the ARN the plan found. An ARN is a reference, never a value.
	Secrets []PlannedSecret `json:"secrets,omitempty"`
	CPU     int             `json:"cpu,omitempty"`
	Memory  int             `json:"memory,omitempty"`
	Cache   bool            `json:"cache,omitempty"`

	Delete       *bool         `json:"delete,omitempty"`
	Last         []string      `json:"last,omitempty"`
	CacheControl []CacheHeader `json:"cache_control,omitempty"`
	AllowShrink  bool          `json:"allow_shrink,omitempty"`
	ReplaceAll   bool          `json:"replace_all,omitempty"`

	// Distributions is set instead of Distribution when a cf-invalidation step
	// names a list; Paths applies to each of them.
	Distribution  string   `json:"distribution,omitempty"`
	Distributions []string `json:"distributions,omitempty"`
	Paths         []string `json:"paths,omitempty"`

	// URL, ExpectStatus and ExpectText of a verify step. Health says the URL
	// came from the service's health block: the step then checks only that
	// address and reads nothing of the ECS service.
	URL          string `json:"url,omitempty"`
	Health       bool   `json:"health,omitempty"`
	ExpectStatus int    `json:"expect_status,omitempty"`
	ExpectText   string `json:"expect_text,omitempty"`

	// Method, Headers and Body of an http-request step: what is sent, with the
	// values filled in at plan time (a Body may still hold step outputs as
	// written). Secrets carry the header name in Env.
	Method  string            `json:"method,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`

	// Source is what an s3-action get found; Matched is what a delete would remove.
	Source  *PinnedSource `json:"source,omitempty"`
	Matched *Matched      `json:"matched,omitempty"`
	// Unreadable says the plan could not read the location (the check says why).
	Unreadable bool `json:"unreadable,omitempty"`

	// git-checkout: the repository, the ref the job named (placeholders filled
	// in) and the commit the plan resolved it to. The run checks out exactly
	// Commit, so a branch that moves after the plan changes nothing.
	Repo   string `json:"repo,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`

	// github-workflow: Repo and Ref (the branch or tag the workflow runs at; the
	// repository's default branch when the job names none, as the plan saw it)
	// above, the workflow's file name and its inputs with placeholders filled in.
	Workflow string            `json:"workflow,omitempty"`
	Inputs   map[string]string `json:"inputs,omitempty"`

	// TerraDuckTel is what the plan resolved for a terraducktel-* step; nil
	// for every other step.
	TerraDuckTel *TerraDuckTelPlan `json:"terraducktel,omitempty"`

	// ecr-promote: From, FromAccount and (here) FromRegion say where the image
	// comes from, To is the service's repository it goes to, Tag the extra tag
	// and Digest the image the plan pinned: the run copies exactly it. Bytes,
	// Outcome ("copy" or "already there") and TagWas (the digest the extra tag
	// points at now, when it is another) are what the plan saw; they are not
	// part of Identity, so an image that arrived meanwhile voids no approval.
	FromRegion string `json:"from_region,omitempty"`
	Tag        string `json:"tag,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Bytes      int64  `json:"bytes,omitempty"`
	Outcome    string `json:"outcome,omitempty"`
	TagWas     string `json:"tag_was,omitempty"`
	// Regions are the step's to_regions, each copied into a repository of the
	// same name in the destination account: the primary region (To) is not
	// among them. Region and To are pinned; Outcome and TagWas are what the
	// plan saw there, outside Identity like the primary's.
	Regions []PromoteRegion `json:"regions,omitempty"`
	// Scan is the step's scan gate and what the plan saw of the source
	// digest's findings. The gate is pinned; what was seen is not part of
	// Identity, since the leg reads the findings again.
	Scan *ScanPlan `json:"scan,omitempty"`
	// Signing is the step's signed_by and what the plan saw of ECR's signing
	// record of the pinned digest; nil when the step has no signed_by. Profile
	// and Wait are pinned; the rest is outside Identity.
	Signing *SigningPlan `json:"signing,omitempty"`

	// SnykCheck is where a snyk-check step's image is; nil for every other
	// step. The step's Digest (above) is the image the plan pinned and Scan
	// its gate (Sources [ScanSourceSnyk]) and what the plan saw.
	SnykCheck *SnykCheckPlan `json:"snyk_check,omitempty"`

	// slack-message: the channel and the message with the placeholders filled
	// in. Values from vars and the like are already escaped for Slack, so the
	// orchestrator posts Text as it stands; an approver approves exactly it.
	Channel string `json:"channel,omitempty"`
	Text    string `json:"text,omitempty"`
	// TextShown is the same message with the filled-in values as they are, for
	// people to read (the plan panel and the command line). It is never sent.
	TextShown string `json:"text_shown,omitempty"`

	// FillIn names the fields that read an output of an earlier step ("env NAME",
	// "command[1]", "text", "payload"). Their placeholders {steps.<step>.<name>}
	// stay as written in the plan, with the literal braces doubled, and are filled
	// in when the leg starts (see internal/steps/outputs). Part of Identity.
	FillIn []string `json:"fill_in,omitempty"`

	// Retry is set when the step may be tried again after a failed leg. Part of
	// Identity, so an approver sees it.
	Retry *PlannedRetry `json:"retry,omitempty"`

	// Batch is set when the step rolls out in waves. Part of Identity, so an
	// approver sees it.
	Batch *PlannedBatch `json:"batch,omitempty"`

	// AllowFailure is set when a leg of the step that fails does not fail the
	// run. Part of Identity, so an approver sees it.
	AllowFailure bool `json:"allow_failure,omitempty"`

	// Restore is set for a restore-publish step: the publish it puts back.
	Restore *RestorePublish `json:"restore,omitempty"`

	// ecs-run-task: the command and container with placeholders filled in, the
	// task definition revision the plan pinned (the service's current one), and
	// whether a new revision with the version's image (Image) is registered from
	// it before the task runs. Container is always the one the plan chose.
	Command []string `json:"command,omitempty"`
	// Entrypoint replaces the chosen container's entrypoint: the leg registers a
	// one-off revision of the task definition for it and deregisters it afterwards.
	Entrypoint     []string `json:"entrypoint,omitempty"`
	Container      string   `json:"container,omitempty"`
	TaskDefinition string   `json:"task_definition,omitempty"`
	NewRevision    bool     `json:"new_revision,omitempty"`

	// log-check: the pattern with placeholders filled in, how many matching
	// lines are allowed (MaxMatches, 0 when max was left out), how long the log
	// is watched and the log groups read. LogGroups are pinned when the service
	// has a logs block; otherwise LogsFromTaskDefinition is set, the leg reads the
	// groups from the service's task definition when it starts, and LogGroups is
	// what the plan saw there (informational, not part of Identity).
	Pattern                string        `json:"pattern,omitempty"`
	MaxMatches             int           `json:"max_matches,omitempty"`
	Watch                  time.Duration `json:"watch,omitempty"`
	LogGroups              []LogGroup    `json:"log_groups,omitempty"`
	LogsFromTaskDefinition bool          `json:"logs_from_task_definition,omitempty"`

	// ec2-action and asg-action: the selector the step looks resources up by
	// and what the plan found. The executor acts only on this pinned set and
	// fails when the live set differs.
	Region    string            `json:"region,omitempty"`
	Tags      map[string]string `json:"tags,omitempty"`
	Instances []PinnedInstance  `json:"instances,omitempty"`
	// rds-action: the databases the plan found, and the tagged cluster members
	// it left out because their cluster is acted on. LeftOut is informational.
	Databases []PinnedDatabase `json:"databases,omitempty"`
	LeftOut   []LeftOutMember  `json:"left_out,omitempty"`
	Groups    []PinnedGroup    `json:"groups,omitempty"`
	// Set is the min, max and desired of an asg-action set, filled in.
	Set *GroupSizes `json:"set,omitempty"`
	// Count is the instance count of an asg-action start for an empty group
	// with nothing recorded.
	Count int `json:"count,omitempty"`

	// lambda-deploy, lambda-invoke, lambda-alias, lambda-shift and
	// lambda-check: the function and what the plan saw of it, for a service
	// whose lambda block names one function (function:), and for lambda-invoke
	// always (it calls one function).
	Lambda *PlannedLambda `json:"lambda,omitempty"`
	// Lambdas is the same, one entry per function acted on in the order of the
	// block, for a service whose lambda block names its functions with
	// functions: (Lambda is then nil, except on lambda-invoke). See LambdaTargets.
	Lambdas []PlannedLambda `json:"lambdas,omitempty"`

	// Terragrunt is what a terragrunt-plan or terragrunt-apply step will run,
	// as the plan pinned it from the job and Admin, Terragrunt.
	Terragrunt *PlannedTerragrunt `json:"terragrunt,omitempty"`

	// Helm is what a helm-* step will run, as the plan pinned it from the
	// job and Admin, Helm.
	Helm *PlannedHelm `json:"helm,omitempty"`

	// K8s is what a k8s-* step will run, as the plan pinned it from the job
	// and Admin, Helm.
	K8s *PlannedK8s `json:"k8s,omitempty"`
	// EKS is what an eks-* step will change, as the plan pinned it from the
	// job, Admin, Helm (the allowed clusters) and what the cluster showed.
	EKS *PlannedEKS `json:"eks,omitempty"`
	// lambda-invoke: the JSON sent, placeholders filled in, and the alias or
	// version called ("" is the unpublished code).
	Payload   string `json:"payload,omitempty"`
	Qualifier string `json:"qualifier,omitempty"`
	// RestoreLambda is set for a restore-lambda step: the alias it points back,
	// when the source step moved the alias of one function.
	RestoreLambda *RestoreLambda `json:"restore_lambda,omitempty"`
	// RestoreLambdas is set instead when the source step moved the aliases of
	// several functions: one entry per function, in the order of the block.
	RestoreLambdas []RestoreLambda `json:"restore_lambdas,omitempty"`
	// cf-origin (Distribution above is the ARN): the behaviour, the origin it
	// uses now and the one it is switched to, pinned with the version of the
	// distribution's configuration the plan read.
	CFOrigin *PlannedOrigin `json:"cf_origin,omitempty"`
	// RestoreCFOrigin is set for a restore-cf-origin step: the behaviour it points back.
	RestoreCFOrigin *RestoreCFOrigin `json:"restore_cf_origin,omitempty"`
	// route53-record and restore-route53-record: the record set the plan read
	// and what the step changes in it (for a restore, Before is what the run
	// left and After what the restore puts back).
	Route53 *PlannedRecord `json:"route53,omitempty"`
	// RestoreRoute53 is set for a restore-route53-record step: the run and step it undoes.
	RestoreRoute53 *RestoreRoute53Source `json:"restore_route53,omitempty"`
	// NotRestored is set, in a restore's plan only, on an entry that stands for a
	// step of the restored run that the restore cannot undo (terraducktel-apply):
	// why, in words. The entry is shown to the approver and never runs.
	NotRestored string `json:"not_restored,omitempty"`
	// events-rule: the event bus (Region and Tags above are the selector), the
	// rules the plan found and the rules matching the tags that AWS services
	// manage and that are therefore left alone. The executor acts only on rules
	// with these names and fails when the live set differs.
	Bus          string       `json:"bus,omitempty"`
	Rules        []PinnedRule `json:"rules,omitempty"`
	ManagedRules []string     `json:"managed_rules,omitempty"`
	// UnsupportedRules are matching rules in a state other than ENABLED and
	// DISABLED (for example ENABLED_WITH_ALL_CLOUDTRAIL_MANAGEMENT_EVENTS):
	// enabling would not put that state back, so they are never touched.
	UnsupportedRules []UnsupportedRule `json:"unsupported_rules,omitempty"`
}

// LogGroup is a CloudWatch log group and its region.
type LogGroup struct {
	Group  string `json:"group"`
	Region string `json:"region"`
}

// PlannedLambda is what a lambda-deploy or lambda-invoke plan pinned about the
// function. The source of a deploy is in the step's From and Source (an S3
// object, pinned by version id or ETag) or in Image (the digest of the group's
// version); a workspace source is read when the step runs.
type PlannedLambda struct {
	Function string `json:"function"`
	Region   string `json:"region"`
	// PackageType is "Zip" or "Image".
	PackageType string `json:"package_type,omitempty"`
	// CodeSHA256 is the hash of the code the function holds now: informational,
	// not part of Identity.
	CodeSHA256 string `json:"code_sha256,omitempty"`
	// Alias is the alias a deploy points at the new version ("" for none), and
	// AliasVersion the version it points at now: what a restore points it back to.
	Alias        string `json:"alias,omitempty"`
	AliasVersion string `json:"alias_version,omitempty"`
	// Image is repository@digest for the image form.
	Image string `json:"image,omitempty"`
	// Restorable says a restore can undo the step: it has an alias.
	Restorable bool `json:"restorable"`

	// AliasWeights are the additional version weights of Alias the plan saw
	// (lambda-alias, lambda-shift): a split alias's routing, nil for an alias
	// on one version. A lambda-alias that resets a split records them, and a
	// restore puts them back.
	AliasWeights map[string]float64 `json:"alias_weights,omitempty"`
	// TargetVersion is the version lambda-alias points Alias at, or the one
	// lambda-shift shifts it to, as the plan resolved it (to: version, or the
	// version of to: alias). "" for a lambda-shift to: step, whose version is
	// read when the leg starts.
	TargetVersion string `json:"target_version,omitempty"`
	// TargetAlias is the alias to: alias named (informational: TargetVersion is
	// what is pinned); TargetStep the lambda-deploy step to: step named.
	TargetAlias string `json:"target_alias,omitempty"`
	TargetStep  string `json:"target_step,omitempty"`
	// InPlace says the alias already points at TargetVersion alone when the
	// plan is made: the step changes nothing and asks no approval.
	InPlace bool `json:"in_place,omitempty"`
	// Qualifier is the alias or version lambda-check reads ("" for the whole function).
	Qualifier string `json:"qualifier,omitempty"`
}

// LambdaTargets are the functions the step acts on: Lambdas, or the one Lambda.
func (s StepPlan) LambdaTargets() []PlannedLambda {
	if len(s.Lambdas) > 0 {
		return s.Lambdas
	}
	if s.Lambda != nil {
		return []PlannedLambda{*s.Lambda}
	}
	return nil
}

// RestoreLambdaTargets are the aliases a restore-lambda step points back:
// RestoreLambdas, or the one RestoreLambda.
func (s StepPlan) RestoreLambdaTargets() []RestoreLambda {
	if len(s.RestoreLambdas) > 0 {
		return s.RestoreLambdas
	}
	if s.RestoreLambda != nil {
		return []RestoreLambda{*s.RestoreLambda}
	}
	return nil
}

// RestoreLambda is what a restore-lambda step pins: the alias of the function
// that the source run moved, the version to point it back at and the version
// the source run set it to. The step moves the alias only while it still
// points at SetVersion. AliasNow is what the plan saw and is not part of
// Identity.
type RestoreLambda struct {
	SourceRun  int64  `json:"source_run"`
	SourceStep string `json:"source_step"`
	Function   string `json:"function"`
	Region     string `json:"region"`
	Alias      string `json:"alias"`
	BackTo     string `json:"back_to"`
	SetVersion string `json:"set_version"`
	AliasNow   string `json:"alias_now,omitempty"`
	// BackToWeights are the additional version weights the alias had before
	// the source step (a lambda-alias that reset a split): the restore puts
	// them back with BackTo. nil puts the alias back on BackTo alone.
	BackToWeights map[string]float64 `json:"back_to_weights,omitempty"`
}

// PlannedOrigin is what a cf-origin plan pinned: Behaviour is "default" or the
// path pattern as the job wrote it, Now the id of the origin that behaviour
// uses, Target the id it is switched to and ETag the version of the
// distribution's configuration the plan read. The run sends that version with
// its update, so a configuration changed since is refused. Unchanged says the
// behaviour already uses Target (the step then changes nothing). Origins lists
// the origin ids the distribution has: informational, not part of Identity.
type PlannedOrigin struct {
	Behaviour string   `json:"behaviour"`
	Now       string   `json:"now"`
	Target    string   `json:"target"`
	ETag      string   `json:"etag"`
	Unchanged bool     `json:"unchanged,omitempty"`
	Origins   []string `json:"origins,omitempty"`
	// NowGroup and TargetGroup say that Now or Target is an origin group, not an origin.
	NowGroup    bool `json:"now_group,omitempty"`
	TargetGroup bool `json:"target_group,omitempty"`
}

// RestoreCFOrigin is what a restore-cf-origin step pins: the behaviour the
// source run switched, the origin to point it back at and the origin the source
// run set it to. The step switches it only while it still uses SetOrigin, and
// sends ETag, the version of the configuration the plan read. Now is the origin
// the plan saw and is not part of Identity.
type RestoreCFOrigin struct {
	SourceRun  int64  `json:"source_run"`
	SourceStep string `json:"source_step"`
	Behaviour  string `json:"behaviour"`
	BackTo     string `json:"back_to"`
	SetOrigin  string `json:"set_origin"`
	ETag       string `json:"etag"`
	Now        string `json:"now,omitempty"`
	// BackToGroup and SetGroup say that BackTo or SetOrigin is an origin group.
	BackToGroup bool `json:"back_to_group,omitempty"`
	SetGroup    bool `json:"set_group,omitempty"`
}

// Route53Record is a whole record as Route 53 returned it, or as the step writes it.
type Route53Record struct {
	SetIdentifier string        `json:"set_identifier,omitempty"`
	Weight        *int64        `json:"weight,omitempty"`
	TTL           *int64        `json:"ttl,omitempty"`
	Values        []string      `json:"values,omitempty"`
	AliasTarget   *Route53Alias `json:"alias_target,omitempty"`
	HealthCheckID string        `json:"health_check_id,omitempty"`
}

// Route53Alias is the target of an alias record.
type Route53Alias struct {
	DNSName              string `json:"dns_name"`
	HostedZoneID         string `json:"hosted_zone_id"`
	EvaluateTargetHealth bool   `json:"evaluate_target_health"`
}

// RecordChange is one record a step changes: Before whole as read (or derived
// from an earlier step), After whole as written.
type RecordChange struct {
	Before Route53Record `json:"before"`
	After  Route53Record `json:"after"`
}

// RecordWeight is a record of a weighted set the step leaves as it is.
type RecordWeight struct {
	SetIdentifier string `json:"set_identifier"`
	Weight        int64  `json:"weight"`
}

// PlannedRecord is what a route53-record plan pinned. Changes holds only the
// records the step changes; SetIdentifiers (sorted) every record of a weighted
// set; Others the records not changed, with their weight. Unchanged says the
// record already is as wanted. ZoneName, Private and Others only inform the
// approver and are not part of Identity.
type PlannedRecord struct {
	Zone           string         `json:"zone"`
	ZoneName       string         `json:"zone_name"`
	Private        bool           `json:"private"`
	Account        string         `json:"account"`
	Name           string         `json:"name"`
	Type           string         `json:"type"`
	Mode           string         `json:"mode"`
	Changes        []RecordChange `json:"changes,omitempty"`
	SetIdentifiers []string       `json:"set_identifiers,omitempty"`
	Others         []RecordWeight `json:"others,omitempty"`
	Unchanged      bool           `json:"unchanged,omitempty"`
}

// RestoreRoute53Source is the run and step a restore-route53-record step undoes.
type RestoreRoute53Source struct {
	SourceRun  int64  `json:"source_run"`
	SourceStep string `json:"source_step"`
}

// RecordChangeIntent is the intent of operation change-record. Its result is
// {"change_id": "..."}.
type RecordChangeIntent struct {
	Zone    string         `json:"zone"`
	Account string         `json:"account"`
	Name    string         `json:"name"`
	Type    string         `json:"type"`
	Mode    string         `json:"mode"`
	Changes []RecordChange `json:"changes"`
}

// UnsupportedRule is a rule an events-rule step leaves alone for its state.
type UnsupportedRule struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// PinnedRule is one EventBridge rule an events-rule step found. Only Name is
// part of Identity; the rest is what the plan saw. Resume says the rule carries
// the yumdrake:resume tag: an earlier disable switched it off.
type PinnedRule struct {
	Name string `json:"name"`
	// ARN is what the tag calls address the rule by.
	ARN   string `json:"arn,omitempty"`
	State string `json:"state"`
	// Schedule is the rule's schedule expression; "" for a rule with an event pattern.
	Schedule string `json:"schedule,omitempty"`
	Resume   bool   `json:"resume,omitempty"`
}

// PinnedInstance is one EC2 instance an ec2-action or ssm-command step found.
// Only ID is part of Identity; Name, State, Platform and PingStatus are what
// the plan saw. Platform is SSM's PlatformType ("" when SSM does not list the
// instance) and PingStatus its ping status.
type PinnedInstance struct {
	ID         string `json:"id"`
	Name       string `json:"name,omitempty"`
	State      string `json:"state"`
	Platform   string `json:"platform,omitempty"`
	PingStatus string `json:"ping_status,omitempty"`
}

// The two kinds of database an rds-action step acts on.
const (
	DatabaseInstance = "instance"
	DatabaseCluster  = "cluster"
)

// PinnedDatabase is one RDS database (a standalone DB instance or a DB cluster)
// an rds-action step found. Only ID and Kind are part of Identity; the rest is
// what the plan saw. Snapshot is the name a do: snapshot step will give, and
// Snapshots how many snapshots taken by Yumdrake the database already has.
type PinnedDatabase struct {
	ID          string   `json:"id"`
	Kind        string   `json:"kind"`
	Engine      string   `json:"engine,omitempty"`
	EngineMode  string   `json:"engine_mode,omitempty"`
	State       string   `json:"state"`
	Members     []string `json:"members,omitempty"`
	ReadReplica bool     `json:"read_replica,omitempty"`
	Snapshot    string   `json:"snapshot,omitempty"`
	Snapshots   int      `json:"snapshots,omitempty"`
}

// LeftOutMember is a tagged member instance of a cluster that is acted on
// through its cluster.
type LeftOutMember struct {
	ID      string `json:"id"`
	Cluster string `json:"cluster"`
}

// StepPlanOf finds the plan of the named step of the named service in a
// manifest's JSON; false when the JSON is not a manifest or has no such step.
func StepPlanOf(manifestJSON []byte, service, step string) (StepPlan, bool) {
	var m Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		return StepPlan{}, false
	}
	for _, svc := range m.Services {
		if svc.Name != service {
			continue
		}
		for _, plan := range svc.Steps {
			if plan.Name == step {
				return plan, true
			}
		}
	}
	return StepPlan{}, false
}

// GroupSizes holds min, max and desired where each may be absent: the sizes an
// asg-action set gives, or the sizes recorded in a group's yumdrake:resume tag.
type GroupSizes struct {
	Min     *int32 `json:"min,omitempty"`
	Max     *int32 `json:"max,omitempty"`
	Desired *int32 `json:"desired,omitempty"`
}

// PinnedGroup is one Auto Scaling group an asg-action step found. Only Name is
// part of Identity; the sizes, Recorded and Refreshing are what the plan saw.
type PinnedGroup struct {
	Name       string      `json:"name"`
	Min        int32       `json:"min"`
	Max        int32       `json:"max"`
	Desired    int32       `json:"desired"`
	Recorded   *GroupSizes `json:"recorded,omitempty"`
	Refreshing bool        `json:"refreshing,omitempty"`
}

// MaxPinnedLeft bounds how many left-alone files a restore plan lists one by one.
const MaxPinnedLeft = 200

// RestorePublish is what a restore-publish step pins about the publish (or
// restore) it puts back. To and ToAccount of the step are the destination the
// source step recorded.
type RestorePublish struct {
	SourceRun  int64  `json:"source_run"`
	SourceStep string `json:"source_step"`
	// Bucket and Prefix are what the source leg's result says it wrote to.
	Bucket string `json:"bucket"`
	Prefix string `json:"prefix"`
	// The saved previous state of the site and the saved plan of the source step.
	ArchiveKey    string `json:"archive_key,omitempty"`
	ArchiveSHA256 string `json:"archive_sha256,omitempty"`
	PlanKey       string `json:"plan_key,omitempty"`
	PlanSHA256    string `json:"plan_sha256,omitempty"`

	// What the plan saw of the live prefix. Informational: the step looks at
	// the live prefix again when it runs, and none of this is part of Identity.
	PutBack     int         `json:"put_back"`
	Remove      int         `json:"remove"`
	AlreadyBack int         `json:"already_back,omitempty"`
	LeftAlone   int         `json:"left_alone"`
	Left        []LeftAlone `json:"left,omitempty"` // up to MaxPinnedLeft
}

// LeftAlone is one file a restore does not touch, and why.
type LeftAlone struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// identitySteps is the steps as Identity sees them: what a restore-publish
// step saw of the live prefix is left out, so a prefix another run changed
// meanwhile does not void an approval; so is what an ec2-action or asg-action
// step saw of its resources' present state (instance states and names, group
// sizes, recorded sizes, a refresh under way, a database's engine, state, members and snapshots, a rule's state and schedule and
// the managed rules left out), while the instance ids, group names and rule
// names stay; so is what an ecr-promote plan saw of the destination (bytes,
// outcome, where the extra tag pointed, in every region; the findings its scan
// gate saw), while the digest it pinned, the regions and the gate stay; so
// are the log groups a log-check plan saw in the task definition, which the leg
// reads again when it starts.
func identitySteps(steps []StepPlan) []StepPlan {
	var out []StepPlan
	for i, step := range steps {
		changed := false
		if step.Restore != nil {
			pinned := *step.Restore
			pinned.PutBack, pinned.Remove, pinned.AlreadyBack, pinned.LeftAlone, pinned.Left = 0, 0, 0, 0, nil
			step.Restore = &pinned
			changed = true
		}
		if step.Use == "ecr-promote" && (step.Bytes != 0 || step.Outcome != "" || step.TagWas != "") {
			step.Bytes, step.Outcome, step.TagWas = 0, "", ""
			changed = true
		}
		if len(step.Regions) > 0 {
			pinned := make([]PromoteRegion, len(step.Regions))
			for i, region := range step.Regions {
				pinned[i] = PromoteRegion{Region: region.Region, To: region.To}
			}
			step.Regions = pinned
			changed = true
		}
		if step.Scan != nil {
			step.Scan = &ScanPlan{Gate: step.Scan.Gate}
			changed = true
		}
		if step.Signing != nil {
			step.Signing = &SigningPlan{Profile: step.Signing.Profile, Wait: step.Signing.Wait}
			changed = true
		}
		if step.Use == "log-check" && step.LogsFromTaskDefinition && len(step.LogGroups) > 0 {
			step.LogGroups = nil
			changed = true
		}
		if step.Lambda != nil && step.Lambda.CodeSHA256 != "" {
			pinned := *step.Lambda
			pinned.CodeSHA256 = ""
			step.Lambda = &pinned
			changed = true
		}
		if len(step.Lambdas) > 0 {
			pinned := make([]PlannedLambda, len(step.Lambdas))
			for i, fn := range step.Lambdas {
				fn.CodeSHA256 = ""
				pinned[i] = fn
			}
			step.Lambdas = pinned
			changed = true
		}
		if step.RestoreLambda != nil && step.RestoreLambda.AliasNow != "" {
			pinned := *step.RestoreLambda
			pinned.AliasNow = ""
			step.RestoreLambda = &pinned
			changed = true
		}
		if len(step.RestoreLambdas) > 0 {
			pinned := make([]RestoreLambda, len(step.RestoreLambdas))
			for i, fn := range step.RestoreLambdas {
				fn.AliasNow = ""
				pinned[i] = fn
			}
			step.RestoreLambdas = pinned
			changed = true
		}
		if step.CFOrigin != nil && len(step.CFOrigin.Origins) > 0 {
			pinned := *step.CFOrigin
			pinned.Origins = nil
			step.CFOrigin = &pinned
			changed = true
		}
		if step.RestoreCFOrigin != nil && step.RestoreCFOrigin.Now != "" {
			pinned := *step.RestoreCFOrigin
			pinned.Now = ""
			step.RestoreCFOrigin = &pinned
			changed = true
		}
		if step.Route53 != nil && (step.Route53.ZoneName != "" || step.Route53.Private || len(step.Route53.Others) > 0) {
			pinned := *step.Route53
			pinned.ZoneName, pinned.Private, pinned.Others = "", false, nil
			step.Route53 = &pinned
			changed = true
		}
		if len(step.Instances) > 0 {
			ids := make([]PinnedInstance, len(step.Instances))
			for j, instance := range step.Instances {
				ids[j] = PinnedInstance{ID: instance.ID}
			}
			step.Instances = ids
			changed = true
		}
		if len(step.Databases) > 0 || len(step.LeftOut) > 0 {
			ids := make([]PinnedDatabase, len(step.Databases))
			for j, database := range step.Databases {
				ids[j] = PinnedDatabase{ID: database.ID, Kind: database.Kind}
			}
			step.Databases, step.LeftOut = ids, nil
			changed = true
		}
		if len(step.Groups) > 0 {
			names := make([]PinnedGroup, len(step.Groups))
			for j, group := range step.Groups {
				names[j] = PinnedGroup{Name: group.Name}
			}
			step.Groups = names
			changed = true
		}
		if len(step.Rules) > 0 || len(step.ManagedRules) > 0 || len(step.UnsupportedRules) > 0 {
			names := make([]PinnedRule, len(step.Rules))
			for j, rule := range step.Rules {
				names[j] = PinnedRule{Name: rule.Name}
			}
			step.Rules, step.ManagedRules, step.UnsupportedRules = names, nil, nil
			changed = true
		}
		if changed {
			if out == nil {
				out = append([]StepPlan(nil), steps...)
			}
			out[i] = step
		}
	}
	if out == nil {
		return steps
	}
	return out
}

// CacheHeader is one Cache-Control rule of an s3-publish step.
type CacheHeader struct {
	Match string `json:"match"`
	Value string `json:"value"`
}

// MaxPinnedObjects bounds how many objects of a prefix are listed one by one
// in a manifest; beyond it the count, total size and list hash stand for them.
const MaxPinnedObjects = 200

// PinnedSource is the S3 input of an s3-action get as the plan saw it. For one
// object, Objects has it. For a prefix, Count, TotalSize and ListHash (a hash
// of the sorted key and ETag list) pin the whole listing, and Objects holds the
// objects themselves up to MaxPinnedObjects.
type PinnedSource struct {
	Prefix    bool           `json:"prefix"`
	Count     int            `json:"count"`
	TotalSize int64          `json:"total_size"`
	ListHash  string         `json:"list_hash,omitempty"`
	Objects   []PinnedObject `json:"objects,omitempty"`
}

// PinnedObject is one S3 object the plan saw.
type PinnedObject struct {
	Key       string `json:"key"`
	ETag      string `json:"etag"`
	VersionID string `json:"version_id,omitempty"`
	Size      int64  `json:"size"`
}

// Matched is what the plan found at the target of an s3-action delete.
type Matched struct {
	Count     int   `json:"count"`
	TotalSize int64 `json:"total_size"`
	// KeysHash is a hash of the sorted keys the plan saw, and Keys the keys
	// themselves up to MaxPinnedObjects: the delete refuses an object under the
	// target that the plan did not see.
	KeysHash string   `json:"keys_hash,omitempty"`
	Keys     []string `json:"keys,omitempty"`
}

// ScalingInfo is the Application Auto Scaling target of a service. Exists is
// false when the service has none; the other fields are then zero.
type ScalingInfo struct {
	Exists bool  `json:"exists"`
	Min    int32 `json:"min"`
	Max    int32 `json:"max"`
	// Suspended is true when dynamic scale-in, scale-out and scheduled scaling
	// are all suspended.
	Suspended bool `json:"suspended"`
}

// SavedState is what an earlier ecs-shutdown recorded on the service.
type SavedState struct {
	Count int32 `json:"count"`
	RunID int64 `json:"run_id"`
	// Scaling is the recorded auto scaling; nil when the shutdown recorded none.
	Scaling *ScalingInfo `json:"scaling,omitempty"`
}

// ConfigItem is one config file pinned for a service.
type ConfigItem struct {
	Kind        string `json:"kind"` // "env" | "toml"
	Name        string `json:"name"`
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Branch      string `json:"branch,omitempty"` // env only
	Commit      string `json:"commit,omitempty"` // env only
	Fallback    bool   `json:"fallback,omitempty"`
	// BranchChosen is set when the user chose Branch for the run (the config
	// branch of the group's selection) instead of the branch following the version.
	BranchChosen        bool     `json:"branch_chosen,omitempty"`     // env only
	SourceVersionID     string   `json:"source_version_id,omitempty"` // toml only, when the bucket has versioning
	SHA256              string   `json:"sha256"`
	ArtifactKey         string   `json:"artifact_key,omitempty"`
	Size                int64    `json:"size"`
	PreviousExists      bool     `json:"previous_exists"`
	PreviousSHA256      string   `json:"previous_sha256,omitempty"`
	PreviousArtifactKey string   `json:"previous_artifact_key,omitempty"`
	Change              string   `json:"change"`                 // "new" | "changed" | "unchanged" | "unknown" (a failed plan could not tell)
	Keys                *KeyDiff `json:"keys,omitempty"`         // env only, when changed
	NotRestored         string   `json:"not_restored,omitempty"` // restore only: why this file is left as it is; "" otherwise
}

// KeyDiff lists env variable names, never values, sorted. Hidden counts the
// names that were left out because they look like values; it is omitted when
// zero so a manifest stored before the field existed reads and encodes alike.
type KeyDiff struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
	Hidden  int      `json:"hidden,omitempty"`
}

// Check is one preflight result. Status: "passed" | "failed" | "not_verified" |
// "warning". Only "failed" stops a run; "warning" is shown and does not block
// (for example a secret past its rotate-by date).
type Check struct {
	Name    string `json:"name"`
	Service string `json:"service"`
	Status  string `json:"status"`
	Detail  string `json:"detail"`
}

// Identity returns the sha256 hex of a canonical JSON encoding of the pinned
// inputs, so two plans of the same inputs have the same identity.
//
// Included: environment, AWS account, inventory commit, job commit; per service
// (sorted by name) name, version, image digest, ECS service ARN, previous task
// definition; per config item (in the given order, which is inventory order)
// kind, name, destination, SHA-256; target task definition (restore only) and
// not-restored reason (restore only), which are omitted when empty so a deploy
// keeps its identity; the config branch is included only when the user chose it.
//
// Steps (the resolved fields and pinned inputs of generic-action steps) are
// included for the services that have any and omitted otherwise, so the identity
// of every plan made before they existed is unchanged.
//
// Excluded: the manifest ID and run ID, label, checks, group, previous version,
// ECR repository, the observed desired and running counts, scaling and saved state, artifact keys, change and key-diff fields, sizes and sources.
// The encoding is fixed by the struct field order below; do not reorder or
// rename fields without a deliberate identity-version change.
func Identity(m Manifest) string {
	return identityOf(m)
}

type childInput struct {
	Step string `json:"step"`
	Job  string `json:"job"`
	ID   string `json:"id"`
}

func identityOf(m Manifest) string {
	type configInput struct {
		Kind        string `json:"kind"`
		Name        string `json:"name"`
		Destination string `json:"destination"`
		SHA256      string `json:"sha256"`
		NotRestored string `json:"not_restored,omitempty"`
		// ChosenBranch is the config branch the user chose; omitted when the
		// branch follows the version, so earlier plans keep their identity.
		ChosenBranch string `json:"chosen_branch,omitempty"`
	}
	type serviceInput struct {
		Name                   string        `json:"name"`
		Version                string        `json:"version"`
		ImageDigest            string        `json:"image_digest"`
		ECSService             string        `json:"ecs_service"`
		PreviousTaskDefinition string        `json:"previous_task_definition"`
		Config                 []configInput `json:"config"`
		TargetTaskDefinition   string        `json:"target_task_definition,omitempty"`
		// DeployStrategy is omitted when empty, so plans without it keep their identity.
		DeployStrategy string `json:"deploy_strategy,omitempty"`
		// Steps are only present for services a generic-action step covers.
		Steps []StepPlan `json:"steps,omitempty"`
	}
	type input struct {
		Scheme          string         `json:"scheme"`
		Environment     string         `json:"environment"`
		AWSAccount      string         `json:"aws_account"`
		InventoryCommit string         `json:"inventory_commit"`
		JobCommit       string         `json:"job_commit"`
		Services        []serviceInput `json:"services"`
		// Children are the jobs the run starts, each by the identity of its plan:
		// omitted when there are none, so a plan without run-job steps keeps its identity.
		Children []childInput `json:"children,omitempty"`
	}

	canonical := input{
		Scheme:          "yumdrake-manifest-v1",
		Environment:     m.Environment,
		AWSAccount:      m.AWSAccount,
		InventoryCommit: m.InventoryCommit,
		JobCommit:       m.JobCommit,
		Services:        make([]serviceInput, 0, len(m.Services)),
	}
	for _, s := range m.Services {
		si := serviceInput{
			Name: s.Name, Version: s.Version, ImageDigest: s.ImageDigest,
			ECSService: s.ECSService, PreviousTaskDefinition: s.PreviousTaskDefinition,
			Config: make([]configInput, 0, len(s.Config)), TargetTaskDefinition: s.TargetTaskDefinition, DeployStrategy: s.DeployStrategy,
			Steps: identitySteps(s.Steps),
		}
		for _, c := range s.Config {
			input := configInput{Kind: c.Kind, Name: c.Name, Destination: c.Destination, SHA256: c.SHA256, NotRestored: c.NotRestored}
			if c.BranchChosen {
				input.ChosenBranch = c.Branch
			}
			si.Config = append(si.Config, input)
		}
		canonical.Services = append(canonical.Services, si)
	}
	sort.SliceStable(canonical.Services, func(i, j int) bool {
		a, b := canonical.Services[i], canonical.Services[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ECSService < b.ECSService
	})

	for _, child := range m.Children {
		canonical.Children = append(canonical.Children, childInput{Step: child.Step, Job: child.Job, ID: Identity(child.Manifest)})
	}
	// Marshaling plain strings and slices cannot fail.
	raw, _ := json.Marshal(canonical)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Failed returns the checks whose status is "failed".
func (m Manifest) Failed() []Check {
	var failed []Check
	for _, c := range m.Checks {
		if c.Status == "failed" {
			failed = append(failed, c)
		}
	}
	// The plan problems of a job the run starts are the problems of the run.
	for _, child := range m.Children {
		for _, c := range child.Manifest.Failed() {
			c.Name = "job " + child.Job + ": " + c.Name
			failed = append(failed, c)
		}
	}
	return failed
}

// Redacted returns a copy without artifact keys; this is what the API serves.
// The receiver is not modified.
func (m Manifest) Redacted() Manifest {
	out := m
	out.Services = make([]Service, len(m.Services))
	for i, s := range m.Services {
		s.Config = append([]ConfigItem(nil), s.Config...)
		for j := range s.Config {
			s.Config[j].ArtifactKey = ""
			s.Config[j].PreviousArtifactKey = ""
		}
		s.Steps = RedactedSteps(s.Steps)
		out.Services[i] = s
	}
	out.Children = make([]ChildPlan, len(m.Children))
	for i, child := range m.Children {
		child.Manifest = child.Manifest.Redacted()
		out.Children[i] = child
	}
	if len(m.Children) == 0 {
		out.Children = nil
	}
	return out
}

// RedactedSteps is a copy of the steps without the stored copies a restore
// step names (keys and checksums of the archive and the saved plan).
func RedactedSteps(steps []StepPlan) []StepPlan {
	out := append([]StepPlan(nil), steps...)
	for i := range out {
		if out[i].Restore != nil {
			kept := *out[i].Restore
			kept.ArchiveKey, kept.ArchiveSHA256, kept.PlanKey, kept.PlanSHA256 = "", "", "", ""
			out[i].Restore = &kept
		}
	}
	return out
}

// PlannedTerragrunt is a terragrunt-plan or terragrunt-apply step as the plan
// pinned it. The image, the run location, the timeouts, the parallelism and the
// retention come from Admin, Terragrunt as they were when the run was planned;
// the leg uses exactly these.
type PlannedTerragrunt struct {
	// From is the workspace folder entry (a git-checkout step's to); Repo and
	// Commit are that checkout's, for people to read ("" when no git-checkout
	// step of the job writes From).
	From   string `json:"from"`
	Repo   string `json:"repo,omitempty"`
	Commit string `json:"commit,omitempty"`
	// Path is the unit, or with All the folder of units, inside From, with
	// placeholders filled in; "." is From itself.
	Path string `json:"path"`
	All  bool   `json:"all,omitempty"`
	// RunIn is the run location; Region its region as the plan saw it.
	RunIn  string `json:"run_in"`
	Region string `json:"region,omitempty"`
	// Image is pinned by digest (repository@sha256:...).
	Image       string `json:"image"`
	CPU         int    `json:"cpu"`
	Memory      int    `json:"memory"`
	Parallelism int    `json:"parallelism"`
	// PlanTimeout and ApplyTimeout bound each task; ApprovalTimeout how long
	// terragrunt-apply waits for its approval.
	PlanTimeout     time.Duration `json:"plan_timeout"`
	ApplyTimeout    time.Duration `json:"apply_timeout,omitempty"`
	ApprovalTimeout time.Duration `json:"approval_timeout,omitempty"`
	AllowDestroy    bool          `json:"allow_destroy,omitempty"`
	// Expect is "no-changes" or "" (terragrunt-plan only).
	Expect string `json:"expect,omitempty"`
	// Outputs are the Terraform outputs the apply gives as step outputs.
	Outputs []string `json:"outputs,omitempty"`
	// Retention is when the plan files are deleted: "run" (with the run's
	// workspace, at the end of the run) or "leg" (at the end of the leg).
	Retention string `json:"retention"`
}

// PromoteRegion is one more region an ecr-promote step copies the image to.
type PromoteRegion struct {
	Region  string `json:"region"`
	To      string `json:"to"`                // repository URI in that region
	Outcome string `json:"outcome,omitempty"` // "copy" or "already there"
	TagWas  string `json:"tag_was,omitempty"`
}

// ScanGate is an ecr-promote step's scan gate as the plan pins it (see
// spec.ScanGate; Wait is in nanoseconds like every duration here).
type ScanGate struct {
	FailOn         string        `json:"fail_on,omitempty"`
	ApproveOn      string        `json:"approve_on,omitempty"`
	Approve        *ScanApprover `json:"approve,omitempty"`
	Required       int           `json:"required,omitempty"` // distinct approvers; 0 means 1
	Wait           time.Duration `json:"wait,omitempty"`
	AllowUnscanned bool          `json:"allow_unscanned,omitempty"`
	// Sources are where the findings are read from, in the order the job
	// names them (ScanSourceECR, ScanSourceSnyk); nil means [ScanSourceECR],
	// so plans written before sources existed read as they did.
	Sources []string `json:"sources,omitempty"`
}

// Scan sources: where a scan gate reads findings.
const (
	ScanSourceECR  = "ecr"  // ECR basic or enhanced scanning of the digest
	ScanSourceSnyk = "snyk" // Snyk Container, matched by the image config digest
)

// SourcesOrDefault returns g.Sources, or [ScanSourceECR] when none are set.
func (g ScanGate) SourcesOrDefault() []string {
	if len(g.Sources) == 0 {
		return []string{ScanSourceECR}
	}
	return g.Sources
}

// ScanSourceSeen is what one source said about the image: its own status and
// reason (as ScanPlan's), and how many findings it had by severity.
type ScanSourceSeen struct {
	Source string         `json:"source"`
	Status string         `json:"status,omitempty"`
	Reason string         `json:"reason,omitempty"`
	Counts map[string]int `json:"counts,omitempty"`
}

// ScanApprover is who may approve what the gate asks about: spec.Approvers
// as the plan pins it (this package does not import spec).
type ScanApprover struct {
	Groups []string `json:"groups,omitempty"`
	Users  []string `json:"users,omitempty"`
}

// Scan statuses, as the plan and the leg name them.
const (
	ScanComplete  = "complete"  // findings are final for now
	ScanPending   = "pending"   // not scanned yet or in progress: wait
	ScanUnscanned = "unscanned" // will not be scanned (failed, unsupported, expired, unavailable)
)

// Scan verdicts.
const (
	ScanPass    = "pass"    // no finding at or above approve_on or fail_on
	ScanApprove = "approve" // an approval is needed before the copy
	ScanFail    = "fail"    // a finding at or above fail_on, or unscanned and not allowed
	ScanWait    = "wait"    // the scan is pending
)

// MaxScanFindings is how many findings a plan keeps; Counts has them all.
const MaxScanFindings = 100

// ScanPlan is what a plan or a leg saw of the scan of the pinned digest (all
// images of a list).
type ScanPlan struct {
	Gate    ScanGate       `json:"gate"`
	Status  string         `json:"status,omitempty"`  // ScanComplete, ScanPending or ScanUnscanned
	Verdict string         `json:"verdict,omitempty"` // ScanPass, ScanApprove, ScanFail or ScanWait
	Reason  string         `json:"reason,omitempty"`  // one line saying why, for people
	Counts  map[string]int `json:"counts,omitempty"`  // by lower-case severity, every finding
	// Findings are the most severe first, then by CVE; at most MaxScanFindings.
	Findings  []ScanFinding `json:"findings,omitempty"`
	Truncated int           `json:"truncated,omitempty"` // findings left out
	// Sources is what each of the gate's sources said, in the gate's order;
	// nil in plans written before sources existed. Status, Reason and Counts
	// above are the merge: the worst status wins and the counts add up.
	Sources []ScanSourceSeen `json:"sources,omitempty"`
}

// ScanFinding is one vulnerability in one package.
type ScanFinding struct {
	// Source is the scan source that reported it; "" means ScanSourceECR.
	Source       string `json:"source,omitempty"`
	CVE          string `json:"cve"`
	Severity     string `json:"severity"` // lower case: critical, high, medium, low, informational, undefined, untriaged
	Package      string `json:"package,omitempty"`
	Version      string `json:"version,omitempty"`
	FixedVersion string `json:"fixed_version,omitempty"` // "" when none is known (basic scanning never says)
	URI          string `json:"uri,omitempty"`
}

// Signing statuses, as the plan and the leg name them.
const (
	SigningComplete = "complete" // ECR's record for the profile is COMPLETE
	SigningPending  = "pending"  // IN_PROGRESS: wait
	SigningFailed   = "failed"   // FAILED, with ECR's failure code and reason
	SigningMissing  = "missing"  // no record for the profile, or one without a status
)

// SigningPlan is an ecr-promote step's signed_by and what was seen of it.
type SigningPlan struct {
	Profile string        `json:"profile"`
	Wait    time.Duration `json:"wait,omitempty"`
	Status  string        `json:"status,omitempty"` // a Signing* value
	// Reason is one line for people, such as "FAILED (SIGNING_FAILED): …".
	Reason string `json:"reason,omitempty"`
}

// SnykCheckPlan is where a snyk-check step's image is, as the plan resolved
// it: the ECR repository (account, region, name) and the tag or digest the
// step named, with placeholders filled in. The pinned digest is
// StepPlan.Digest. All of it is part of Identity.
type SnykCheckPlan struct {
	Account    string `json:"account"`
	Region     string `json:"region"`
	Repository string `json:"repository"`
	Reference  string `json:"reference"` // a tag, or sha256:<hex> when the step named a digest
}
