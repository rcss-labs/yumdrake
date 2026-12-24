// The types below are the plan of a run as the server sends it (GET /runs/{id}/plan),
// reduced to the fields the CLI shows. Fields it does not show are ignored when
// the plan is decoded.
package apispec

import "time"

// Kinds of database an RDS step covers.
const (
	DatabaseInstance = "instance"
	DatabaseCluster  = "cluster"
)

// GroupSizes holds min, max and desired where each may be absent: the sizes an
// asg-action set gives, or the sizes recorded in a group's yumdrake:resume tag.
type GroupSizes struct {
	Min     *int32 `json:"min,omitempty"`
	Max     *int32 `json:"max,omitempty"`
	Desired *int32 `json:"desired,omitempty"`
}

// LeftAlone is one file a restore does not touch, and why.
type LeftAlone struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// LeftOutMember is a tagged member instance of a cluster that is acted on
// through its cluster.
type LeftOutMember struct {
	ID      string `json:"id"`
	Cluster string `json:"cluster"`
}

// LogGroup is a CloudWatch log group and its region.
type LogGroup struct {
	Group  string `json:"group"`
	Region string `json:"region"`
}

// Matched is what the plan found at the target of an s3-action delete.
type Matched struct {
	Count     int   `json:"count"`
	TotalSize int64 `json:"total_size"`
}

// PinnedDatabase is one RDS database (a standalone DB instance or a DB cluster)
// an rds-action step found. Snapshot is the name a do: snapshot step will give, and
// Snapshots how many snapshots taken by Yumdrake the database already has.
type PinnedDatabase struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Engine string `json:"engine,omitempty"`

	State string `json:"state"`

	Snapshot  string `json:"snapshot,omitempty"`
	Snapshots int    `json:"snapshots,omitempty"`
}

// PinnedGroup is one Auto Scaling group an asg-action step found.
type PinnedGroup struct {
	Name     string      `json:"name"`
	Min      int32       `json:"min"`
	Max      int32       `json:"max"`
	Desired  int32       `json:"desired"`
	Recorded *GroupSizes `json:"recorded,omitempty"`
}

// PinnedInstance is one EC2 instance an ec2-action or ssm-command step found.
// Platform is SSM's PlatformType ("" when SSM does not list the
// instance) and PingStatus its ping status.
type PinnedInstance struct {
	ID         string `json:"id"`
	Name       string `json:"name,omitempty"`
	State      string `json:"state"`
	Platform   string `json:"platform,omitempty"`
	PingStatus string `json:"ping_status,omitempty"`
}

// PinnedObject is one S3 object the plan saw.
type PinnedObject struct {
	Key       string `json:"key"`
	ETag      string `json:"etag"`
	VersionID string `json:"version_id,omitempty"`
	Size      int64  `json:"size"`
}

// PinnedRule is one EventBridge rule an events-rule step found. Resume says the rule carries
// the yumdrake:resume tag: an earlier disable switched it off.
type PinnedRule struct {
	Name string `json:"name"`

	State string `json:"state"`
	// Schedule is the rule's schedule expression; "" for a rule with an event pattern.
	Schedule string `json:"schedule,omitempty"`
	Resume   bool   `json:"resume,omitempty"`
}

// PinnedSource is the S3 input of an s3-action get as the plan saw it. For one
// object, Objects has it. For a prefix, Count and TotalSize describe the whole listing, and Objects holds the
// objects themselves.
type PinnedSource struct {
	Prefix    bool  `json:"prefix"`
	Count     int   `json:"count"`
	TotalSize int64 `json:"total_size"`

	Objects []PinnedObject `json:"objects,omitempty"`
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
	// CodeSHA256 is the hash of the code the function holds now.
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
	// (lambda-alias, lambda-shift): nil for an alias on one version.
	AliasWeights map[string]float64 `json:"alias_weights,omitempty"`
	// TargetVersion is the version lambda-alias points Alias at, or the one
	// lambda-shift shifts it to. "" for a lambda-shift to: step, whose version is
	// read when the leg starts.
	TargetVersion string `json:"target_version,omitempty"`
	// TargetAlias is the alias to: alias named; TargetStep the lambda-deploy step to: step named.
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

// PlannedOrigin is what a cf-origin plan pinned: Behaviour is "default" or the
// path pattern as the job wrote it, Now the id of the origin that behaviour
// uses and Target the id it is switched to. Unchanged says the
// behaviour already uses Target (the step then changes nothing).
type PlannedOrigin struct {
	Behaviour string `json:"behaviour"`
	Now       string `json:"now"`
	Target    string `json:"target"`
	ETag      string `json:"etag"`
	Unchanged bool   `json:"unchanged,omitempty"`

	// NowGroup and TargetGroup say that Now or Target is an origin group, not an origin.
	NowGroup    bool `json:"now_group,omitempty"`
	TargetGroup bool `json:"target_group,omitempty"`
}

// Terragrunt is a terragrunt-plan or terragrunt-apply step as the plan pinned
// it. Repo and Commit are for people to read; the timeouts are nanoseconds.
type Terragrunt struct {
	From   string `json:"from"`
	Repo   string `json:"repo,omitempty"`
	Commit string `json:"commit,omitempty"`
	Path   string `json:"path"`
	All    bool   `json:"all,omitempty"`
	RunIn  string `json:"run_in"`
	Region string `json:"region,omitempty"`
	Image  string `json:"image"`

	CPU         int           `json:"cpu"`
	Memory      int           `json:"memory"`
	Parallelism int           `json:"parallelism"`
	PlanTimeout time.Duration `json:"plan_timeout"`
	// ApplyTimeout and ApprovalTimeout are for terragrunt-apply.
	ApplyTimeout    time.Duration `json:"apply_timeout,omitempty"`
	ApprovalTimeout time.Duration `json:"approval_timeout,omitempty"`
	AllowDestroy    bool          `json:"allow_destroy,omitempty"`
	// Expect is "no-changes" or "" (terragrunt-plan only).
	Expect  string   `json:"expect,omitempty"`
	Outputs []string `json:"outputs,omitempty"`
	// Retention is "run" (plan files deleted at the end of the run) or "leg"
	// (at the end of the step).
	Retention string `json:"retention"`
}

// PlannedRecord is what a route53-record plan pinned. Changes holds only the
// records the step changes; SetIdentifiers (sorted) every record of a weighted
// set; Others the records not changed, with their weight. Unchanged says the
// record already is as wanted.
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

// PlannedRetry is a step's retry rule: the total number of tries and the wait
// before each new one (nanoseconds, like every duration in the plan).
type PlannedRetry struct {
	Attempts int           `json:"attempts"`
	Wait     time.Duration `json:"wait"`
}

// PlannedSecret is one secret a run-code step uses: the environment variable
// it is given as, the name job files use and the ARN the plan pinned.
type PlannedSecret struct {
	Env  string `json:"env"`
	Name string `json:"name"`
	ARN  string `json:"arn"`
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

// RestoreCFOrigin is what a restore-cf-origin step pins: the behaviour the
// source run switched, the origin to point it back at and the origin the source
// run set it to.
type RestoreCFOrigin struct {
	SourceRun  int64  `json:"source_run"`
	SourceStep string `json:"source_step"`
	Behaviour  string `json:"behaviour"`
	BackTo     string `json:"back_to"`
	SetOrigin  string `json:"set_origin"`
}

// RestoreLambda is what a restore-lambda step pins: the alias of the function
// that the source run moved, the version to point it back at and the version
// the source run set it to.
type RestoreLambda struct {
	SourceRun int64 `json:"source_run"`

	Function   string `json:"function"`
	Region     string `json:"region"`
	Alias      string `json:"alias"`
	BackTo     string `json:"back_to"`
	SetVersion string `json:"set_version"`
	// BackToWeights are the additional version weights the alias had before the
	// source step (a lambda-alias that reset a split): nil puts it back on BackTo alone.
	BackToWeights map[string]float64 `json:"back_to_weights,omitempty"`
}

// RestorePublish is what a restore-publish step pins about the publish (or
// restore) it puts back. To and ToAccount of the step are the destination the
// source step recorded.
type RestorePublish struct {
	SourceRun int64 `json:"source_run"`

	// What the plan saw of the live prefix.
	PutBack int `json:"put_back"`
	Remove  int `json:"remove"`

	LeftAlone int         `json:"left_alone"`
	Left      []LeftAlone `json:"left,omitempty"`
}

// RestoreRoute53Source is the run and step a restore-route53-record step undoes.
type RestoreRoute53Source struct {
	SourceRun  int64  `json:"source_run"`
	SourceStep string `json:"source_step"`
}

// Route53Alias is the target of an alias record.
type Route53Alias struct {
	DNSName string `json:"dns_name"`
}

// Route53Record is a whole record as Route 53 returned it, or as the step writes it.
type Route53Record struct {
	SetIdentifier string `json:"set_identifier,omitempty"`
	Weight        *int64 `json:"weight,omitempty"`

	AliasTarget *Route53Alias `json:"alias_target,omitempty"`
}

// StepPlan is one step of a service's group as the plan resolved it. Only the
// fields the step's action takes are set. Accounts and regions are the
// effective ones: a field the job left out is filled with the environment's
// account.
type StepPlan struct {
	Name string `json:"name"`
	Use  string `json:"use"`
	Do   string `json:"do,omitempty"`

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
	// timeout the plan pinned.
	Shell          string        `json:"shell,omitempty"`
	MaxConcurrency int           `json:"max_concurrency,omitempty"`
	CommandTimeout time.Duration `json:"command_timeout,omitempty"`
	// Secrets are the secrets the code gets as environment variables, pinned
	// to the ARN the plan found. An ARN is a reference, never a value.
	Secrets []PlannedSecret `json:"secrets,omitempty"`
	CPU     int             `json:"cpu,omitempty"`
	Memory  int             `json:"memory,omitempty"`
	Cache   bool            `json:"cache,omitempty"`
	// Terragrunt is set for a terragrunt-plan or terragrunt-apply step.
	Terragrunt *Terragrunt `json:"terragrunt,omitempty"`
	// EKS is set for an eks-nodegroup or eks-addon step.
	EKS *PlannedEKS `json:"eks,omitempty"`

	Delete *bool    `json:"delete,omitempty"`
	Last   []string `json:"last,omitempty"`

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
	// in) and the commit the plan resolved it to.
	Repo   string `json:"repo,omitempty"`
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`

	// github-workflow: Repo and Ref (the branch or tag the workflow runs at; the
	// repository's default branch when the job names none, as the plan saw it)
	// above, the workflow's file name and its inputs with placeholders filled in.
	Workflow string            `json:"workflow,omitempty"`
	Inputs   map[string]string `json:"inputs,omitempty"`

	// ecr-promote: From, FromAccount and (here) FromRegion say where the image
	// comes from, To is the service's repository it goes to, Tag the extra tag
	// and Digest the image the plan pinned. Bytes
	// and Outcome ("copy" or "already there") are what the plan saw.
	FromRegion string `json:"from_region,omitempty"`
	Tag        string `json:"tag,omitempty"`
	Digest     string `json:"digest,omitempty"`
	Bytes      int64  `json:"bytes,omitempty"`
	Outcome    string `json:"outcome,omitempty"`

	// slack-message: the channel and the message with the placeholders filled
	// in. Values from vars and the like are already escaped for Slack, so the
	// orchestrator posts Text as it stands.
	Channel string `json:"channel,omitempty"`
	Text    string `json:"text,omitempty"`
	// TextShown is the same message with the filled-in values as they are, for
	// people to read (the plan panel and the command line). It is never sent.
	TextShown string `json:"text_shown,omitempty"`

	// FillIn names the fields that read an output of an earlier step ("env NAME",
	// "command[1]", "text", "payload"). Their placeholders {steps.<step>.<name>}
	// stay as written in the plan and are filled in when the leg starts.
	FillIn []string `json:"fill_in,omitempty"`

	// Retry is set when the step may be tried again after a failed leg.
	Retry *PlannedRetry `json:"retry,omitempty"`

	// AllowFailure is set when a leg of the step that fails does not fail the
	// run.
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
	// what the plan saw there.
	Pattern                string        `json:"pattern,omitempty"`
	MaxMatches             int           `json:"max_matches,omitempty"`
	Watch                  time.Duration `json:"watch,omitempty"`
	LogGroups              []LogGroup    `json:"log_groups,omitempty"`
	LogsFromTaskDefinition bool          `json:"logs_from_task_definition,omitempty"`

	Instances []PinnedInstance `json:"instances,omitempty"`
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

	// lambda-deploy, lambda-invoke, lambda-alias, lambda-shift and lambda-check:
	// the function and what the plan saw of it, for a service whose lambda block
	// names one function. Lambdas is the same for a service with functions:
	// one entry per function, in the order of the block (Lambda is then nil,
	// except on lambda-invoke). See LambdaTargets.
	Lambda  *PlannedLambda  `json:"lambda,omitempty"`
	Lambdas []PlannedLambda `json:"lambdas,omitempty"`
	// lambda-invoke: the JSON sent, placeholders filled in, and the alias or
	// version called ("" is the unpublished code).
	Payload   string `json:"payload,omitempty"`
	Qualifier string `json:"qualifier,omitempty"`
	// RestoreLambda is set for a restore-lambda step: the alias it points back,
	// when the source step moved the alias of one function. RestoreLambdas is set
	// instead when it moved several: one entry per function, in the order of the block.
	RestoreLambda  *RestoreLambda  `json:"restore_lambda,omitempty"`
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

// UnsupportedRule is a rule an events-rule step leaves alone for its state.
type UnsupportedRule struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// PlannedEKS is an eks-* step as the plan pinned it. The targets are the
// step's, placeholders filled in; the Current* fields are what the cluster
// showed when the run was planned.
type PlannedEKS struct {
	RunIn          string `json:"run_in"`
	Region         string `json:"region"`
	Cluster        string `json:"cluster"`
	ClusterVersion string `json:"cluster_version,omitempty"`

	// eks-nodegroup: Do is "update-version" or "scale".
	Nodegroup         string `json:"nodegroup,omitempty"`
	Do                string `json:"do,omitempty"`
	KubernetesVersion string `json:"kubernetes_version,omitempty"`
	ReleaseVersion    string `json:"release_version,omitempty"`
	Min               *int32 `json:"min,omitempty"`
	Max               *int32 `json:"max,omitempty"`
	Desired           *int32 `json:"desired,omitempty"`
	// Current is the node group as the plan saw it; nil for eks-addon.
	Current *EKSNodegroupState `json:"current,omitempty"`

	// eks-addon: Version is the exact add-on version to update to;
	// ResolveConflicts is "none", "preserve" or "overwrite".
	Addon            string `json:"addon,omitempty"`
	Version          string `json:"version,omitempty"`
	ResolveConflicts string `json:"resolve_conflicts,omitempty"`
	CurrentVersion   string `json:"current_version,omitempty"`

	// InPlace says the plan found the targets already in place.
	InPlace         bool          `json:"in_place,omitempty"`
	ApprovalTimeout time.Duration `json:"approval_timeout,omitempty"`
}

// EKSNodegroupState is what a node group showed when the plan read it.
type EKSNodegroupState struct {
	Status         string `json:"status"`
	Version        string `json:"version"`
	ReleaseVersion string `json:"release_version"`
	Min            int32  `json:"min"`
	Max            int32  `json:"max"`
	Desired        int32  `json:"desired"`
}
