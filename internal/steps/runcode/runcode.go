// Package runcode is the "run-code" step: it runs the job's own shell code in a
// one-off Fargate task, usually on Spot, and moves files between the run's
// workspace and the task through presigned links.
//
// A step without run_in runs the task in Yumdrake's own account, started with
// the runner's own AWS identity. A step with run_in runs it in the run location
// of that name in the account of the run's environment: the runner then uses
// the deployment role of that account for ECS, CloudWatch Logs and Secrets
// Manager, and the task definition carries the location's roles, log group and
// network (see place.go). The workspace stays in Yumdrake's own bucket and the
// task reaches it only through presigned links. Either way the task gets neither
// the runner's identity nor a deployment role: only a short command that
// fetches a bootstrap script from the workspace through one presigned link. The script
// downloads the workspace entries the step may read, runs the code with the
// step's variables, and uploads the paths the step keeps, each through a link
// for exactly that key. The task's execution role pulls the image and writes
// the log; its optional task role is what the code itself runs as and Yumdrake
// needs it to have no permission at all.
//
// A task is started through Env.Do (operation "run-task", never
// "update-service" or "put-config", so the run is not offered a Restore). Its
// startedBy value is derived from the run, the leg and the Spot attempt, so an
// attempt that took over finds the task by ListTasks instead of starting a
// second one. Failure text carries ECS or AWS codes and request ids only; no
// presigned link ever reaches a log line, an outcome or the manifest.
//
// IAM actions the runner's own role needs: ecs:RegisterTaskDefinition,
// ecs:DescribeTaskDefinition, ecs:RunTask, ecs:DescribeTasks, ecs:ListTasks,
// ecs:StopTask, iam:PassRole on the execution (and task) role,
// logs:GetLogEvents, secretsmanager:GetSecretValue on the secrets the steps
// use (to mask them in the log; see secrets.go), and read, write and delete on
// the workspace bucket. The execution role needs the same permission, and
// kms:Decrypt for a customer-managed key, because ECS reads the secrets with it.
package runcode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// Operation names. Neither is "update-service" or "put-config".
const (
	opRunTask      = "run-task"
	opStopTask     = "stop-task"
	opRegisterTask = "register-task-definition"
)

const (
	containerName  = "code"
	logStreamPref  = "yumdrake"
	defaultTimeout = 30 * time.Minute
	// linkMargin is added to the step's timeout for the life of a link: the task
	// needs time to start and the uploads come last.
	linkMargin = 10 * time.Minute
	// bootstrapLinkLife is the life of the link in the task's start command. That
	// link is readable by whoever may describe the task, so it lives only as
	// long as a task needs to start and fetch the script.
	bootstrapLinkLife = 10 * time.Minute
	// minLinkLife is the least credential life left for which a task is started.
	minLinkLife = 5 * time.Minute
	// stopGrace is how long a task that was asked to stop may keep running.
	stopGrace = 3 * time.Minute
	// readFailureLimit is how long reads of the task may fail in a row.
	readFailureLimit = 2 * time.Minute
	// findGrace is how many looks at ECS, one poll apart, an attempt gives a task
	// whose start is in doubt before it ends the leg unknown.
	findAttempts = 4
	// maxListPages bounds how many pages of a cluster's stopped tasks are read.
	maxListPages = 10
)

// Bounds on what is copied from the task's log into the leg log.
const (
	maxLogLines    = 2000
	maxLogBytes    = 256 << 10
	maxLogLineSize = 4 << 10
)

// maxOverrideChars is ECS's limit for the overrides of a RunTask call; the
// task's command is the only thing in them.
const maxOverrideChars = 8192

// Clock lets tests run the waits without real time.
type Clock interface {
	Now() time.Time
	// Sleep waits d or until ctx ends, and returns ctx's error in that case.
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// WorkspaceDeps is the run workspace as the runner uses it.
type WorkspaceDeps struct {
	Bucket string
	Prefix string // YUMDRAKE_WORKSPACE_PREFIX
	Limits workspace.Limits
}

// Deps are what the executor needs from the outside.
type Deps struct {
	Config config.RunCode
	ECS    ECSAPI
	Logs   LogsAPI
	// Secrets is the runner's own identity's client for reading the values of a
	// step's secrets, only to mask them in the log; a secret of another account
	// is read with that account's deployment role (AWS and LocationClients).
	Secrets   SecretsAPI
	Presign   Presigner
	Store     Store
	Workspace WorkspaceDeps
	// Inventory returns the inventory snapshot the run was planned against; the
	// step's vars come from it. Nil means no vars.
	Inventory func(ctx context.Context, snapshotID int64) (spec.Inventory, error)
	// SecretsAccount is Yumdrake's own AWS account (YUMDRAKE_SECRETS_ACCOUNT),
	// where a step without run_in runs its task. A leg with secrets fails when it
	// is empty: the accounts of the pinned secrets cannot be rechecked.
	SecretsAccount string
	// Region is the runner's region, put in the task's log configuration.
	Region string
	// AWS returns the deployment credentials of an account, as in
	// ecsruntask.Deps: a step with run_in starts its task, reads its log and
	// reads its secrets through them. Nil means no step may use run_in.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// LocationClients builds the clients for a run location (and for the
	// secrets of another account) from those credentials; nil means real ones.
	LocationClients func(cfg aws.Config) (ECSAPI, LogsAPI, SecretsAPI)
	PollEvery       time.Duration // default 5s
	DefaultTimeout  time.Duration // default 30m
	Clock           Clock         // nil means real time
}

// Result is the leg's result.
type Result struct {
	// Reused says the kept entries came from the cache and no task ran.
	Reused bool `json:"reused,omitempty"`
	// Tasks is how many tasks were started (more than one after Spot interruptions).
	Tasks int `json:"tasks,omitempty"`
	// ExitStatus is the code's exit status when a task ran.
	ExitStatus *int     `json:"exit_status,omitempty"`
	Kept       []string `json:"kept,omitempty"`
	// KeptOutputs pins each kept entry as the step verified it: readers of the
	// output can check that what they read is that object.
	KeptOutputs []KeptOutput `json:"kept_outputs,omitempty"`
}

// KeptOutput is one kept entry as it was when the step confirmed it. ETag is
// as S3 gives it (with its quotes); VersionID is set on a versioned bucket.
type KeptOutput struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"` // "file" or "folder"
	ETag      string `json:"etag"`
	VersionID string `json:"version_id,omitempty"`
	Size      int64  `json:"size"`
}

type executor struct {
	d Deps
	// secrets reads each secret with the identity of its ARN's account.
	secrets SecretsAPI
}

// New returns the "run-code" executor.
func New(d Deps) runner.Executor { return newExecutor(d) }

func newExecutor(d Deps) *executor {
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = defaultTimeout
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	return &executor{d: d, secrets: NewAccountSecrets(d.Secrets, d.SecretsAccount, d.AWS, d.LocationClients)}
}

// state is what a leg checkpoints.
type state struct {
	// Spot is the number of the Spot attempt in progress (0 for the first task).
	Spot int `json:"spot"`
	// Started is when the step first started; its timeout counts from then.
	Started time.Time `json:"started,omitempty"`
	// Interrupted is how many tasks Spot capacity reclaimed, FetchRetried that a
	// task that could not fetch its script was started once more.
	Interrupted  int  `json:"interrupted,omitempty"`
	FetchRetried bool `json:"fetch_retried,omitempty"`
	// Marks is what each kept path held before the current task started.
	Marks map[string]keepMark `json:"marks,omitempty"`
	// LogEvents is how many log events were copied, so a takeover does not copy them again.
	LogEvents int `json:"log_events,omitempty"`
}

type leg struct {
	x     *executor
	ctx   context.Context
	env   runner.Env
	task  queue.Claimed
	plan  manifest.StepPlan
	plans []manifest.StepPlan // every step plan of the service, for the cache key
	step  spec.Step

	// What the leg's task is made of. Execute fills it from the plan and the
	// step of the job snapshot, RunTask from its Task; nothing below the entry
	// points reads plan or step for these (plan and step still serve the cache,
	// the outputs file and the secrets, which only run-code's own steps have).
	stepName string
	image    string
	cpu      int
	memory   int
	runIn    string
	code     string
	dir      string
	keep     []string
	secrets  []manifest.PlannedSecret
	retries  int
	// phase is empty for a run-code step; for a Task it tells the tasks of one
	// leg apart in startedBy, operation keys and script keys.
	phase string
	// asTask says the leg runs a Task: its reads, own entries and variables
	// come from the fields below, and it has no cache, secrets or outputs file.
	asTask         bool
	reads          []string
	own            []KeptOutput
	taskVars       []Var
	finishOnCancel bool
	// pl is where the task runs and the clients that reach it.
	pl       place
	ws       *workspace.Workspace
	timeout  time.Duration
	deadline time.Time
	ops      []opRecord
	st       state
	res      Result
	// outputs are the values the step wrote for later steps, set once they
	// have been checked.
	outputs map[string]string

	// scriptsPending says that start-up scripts may be in the workspace, and
	// scriptWarned that a failed deletion was already reported.
	scriptsPending bool
	scriptWarned   bool

	// links are every presigned link made, to scrub them from anything shown.
	links []string
	logs  logCopier
	// masks replaces the values of the step's secrets in anything shown. Nil
	// when the step has no secrets. It holds the values: it is never logged.
	masks *masker
}

// opRecord is the part of a recorded operation the leg looks at.
type opRecord struct {
	Name, Key, State string
	Result           []byte
}

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task}
	if task.Step == nil {
		return end("failed", "the leg has no step", "")
	}
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		env.Log("error", "The run's manifest could not be read.")
		return end("failed", "the run's manifest could not be read", "")
	}
	found := false
	for _, service := range m.Services {
		if service.Name != task.Leg.Service {
			continue
		}
		l.plans = service.Steps
		for _, plan := range service.Steps {
			if plan.Name == task.Step.Name {
				l.plan, found = plan, true
			}
		}
	}
	if !found {
		env.Log("error", "The run's plan has nothing for this step and service.")
		return end("failed", "the run's plan has no plan for this step and service", "")
	}
	if l.plan.Unreadable {
		env.Log("error", "The plan could not read what this step works on.")
		return end("failed", "the plan could not read what this step works on", "see the plan's failed checks")
	}
	l.step = stepParameters(task.Run.JobSnapshot, task.Step.Name)
	sum := sha256.Sum256([]byte(l.step.Code))
	if l.step.Code == "" || hex.EncodeToString(sum[:]) != l.plan.CodeSHA256 {
		env.Log("error", "The step's code is not the code the plan showed.")
		return end("failed", "the step's code is not the code the plan showed", "run the plan again")
	}
	l.stepName, l.image, l.cpu, l.memory = l.step.Name, l.plan.Image, l.plan.CPU, l.plan.Memory
	l.runIn, l.code, l.dir, l.keep = l.step.RunIn, l.step.Code, l.plan.Path, l.plan.Keep
	l.secrets, l.retries = l.plan.Secrets, l.step.EffectiveRetries()
	if out := l.checkConfigured(); out != nil {
		return *out
	}
	timeout := x.d.DefaultTimeout
	if task.Step.Timeout > 0 {
		timeout = task.Step.Timeout
	}
	if out := l.begin(timeout, true); out != nil {
		return *out
	}
	out := l.run()
	l.removeScripts()
	return l.scrub(out)
}

// checkConfigured ends the leg when the runner lacks what a task needs.
func (l *leg) checkConfigured() *queue.Outcome {
	x, env := l.x, l.env
	if l.runIn == "" { // a step with run_in uses its location, not the runner's own settings
		missing := x.d.Config.Missing()
		if x.d.Region == "" {
			missing = append(missing, "AWS_REGION")
		}
		if len(missing) > 0 {
			env.Log("error", "run-code is not configured on this runner.")
			out := end("failed", "run-code is not configured on the runner", "unset: "+strings.Join(missing, ", "))
			return &out
		}
	}
	if x.d.Workspace.Bucket == "" {
		env.Log("error", "The run workspace is not configured on this runner.")
		out := end("failed", "the run workspace is not configured on the runner", "YUMDRAKE_WORKSPACE_BUCKET is not set")
		return &out
	}
	return nil
}

// begin opens the leg's workspace, reads its earlier operations and saved
// progress and sets its deadline. cancelFirst ends a leg that was cancelled
// before it did anything (a leg with phases may have operations of another
// phase, so RunTask leaves that check to the start of its own task).
func (l *leg) begin(timeout time.Duration, cancelFirst bool) *queue.Outcome {
	x, env, ctx, task := l.x, l.env, l.ctx, l.task
	l.timeout = timeout
	l.ws = workspace.New(x.d.Store, x.d.Workspace.Bucket, x.d.Workspace.Prefix, task.Run.ID, task.Leg.Service, x.d.Workspace.Limits)
	l.logs = logCopier{}

	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		out := end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
		return &out
	}
	for _, op := range ops {
		if l.phase != "" && !l.ownsOp(op.Name, op.Key) {
			continue
		}
		l.ops = append(l.ops, opRecord{Name: op.Name, Key: op.Key, State: op.State, Result: op.Result})
	}
	if cancelFirst && len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was started.")
		out := end("cancelled", "cancelled before the code was started", "")
		return &out
	}
	if found, err := env.Resume(&l.st); err != nil {
		env.Log("error", "The leg's saved progress could not be read.")
		out := end("unknown", "could not read the leg's saved progress", resolve.ErrorDetail("reading progress", err))
		return &out
	} else if !found {
		l.st = state{}
	}
	// The timeout counts from the first start of the step, so a takeover keeps
	// the deadline of the attempt before it (and the links made for it).
	if l.st.Started.IsZero() {
		l.st.Started = x.d.Clock.Now()
	}
	l.deadline = l.st.Started.Add(l.timeout)
	l.scriptsPending = true // an earlier attempt may have left one
	return nil
}

// stepParameters finds the step in the run's job snapshot.
func stepParameters(snapshot []byte, name string) spec.Step {
	var job spec.Job
	if json.Unmarshal(snapshot, &job) != nil {
		return spec.Step{}
	}
	for _, s := range job.AllSteps() {
		if s.Name == name {
			return s
		}
	}
	return spec.Step{}
}

// run is the step: reuse a cached build, or run the code in a task, retrying
// after Spot interruptions.
func (l *leg) run() queue.Outcome {
	if out := l.checkSecretAccounts(); out != nil {
		return *out
	}
	if out := l.resolvePlace(); out != nil {
		return *out
	}
	vars, out := l.variables()
	if out != nil {
		return *out
	}
	inputs, out := l.inputs()
	if out != nil {
		return *out
	}
	cache := l.newCache(inputs, vars)
	if cache != nil && l.declaresOutputs() {
		// A reused build runs no code, so it has no outputs (the files refuse the
		// combination; this keeps an old job from reusing one).
		l.env.Log("info", "cache is on, but the step has outputs, which only a run of the code makes, so it is not reused.")
		cache = nil
	}
	if cache != nil {
		if hit, out := cache.restore(); out != nil {
			return *out
		} else if hit {
			l.env.Log("ok", "reused the output of an earlier identical build")
			l.res = Result{Reused: true, Kept: append([]string(nil), l.keep...), KeptOutputs: cache.kept}
			return l.succeeded()
		}
	}

	// The values are read only to mask them; a task never starts unmasked.
	if out := l.loadMasks(); out != nil {
		return *out
	}
	retries := l.retries
	for spot := l.st.Spot; ; spot++ {
		l.st.Spot = spot
		taskARN, out := l.startOrAdopt(spot, inputs, vars)
		if out != nil {
			return *out
		}
		verdict := l.wait(taskARN, spot)
		switch verdict.kind {
		case verdictOutcome:
			return verdict.outcome
		case verdictFetchFailed:
			l.env.Log("warn", "The task could not fetch its start-up script (its link may have expired before the task started); starting it again once.")
			l.st.FetchRetried = true
			l.st.Spot, l.st.LogEvents = spot+1, 0
			l.logs = logCopier{}
			if out := l.checkpoint(); out != nil {
				return *out
			}
			continue
		case verdictInterrupted:
			interrupted := l.st.Interrupted + 1
			if l.st.Interrupted >= retries {
				l.env.Log("error", fmt.Sprintf("The task was interrupted %d %s; the retries are used up.", interrupted, times(interrupted)))
				return end("failed", fmt.Sprintf("interrupted %d %s by Spot capacity being reclaimed", interrupted, times(interrupted)), "raise retries_on_interruption, or use a capacity provider that is not Spot")
			}
			l.env.Log("warn", fmt.Sprintf("The task was interrupted by Spot capacity being reclaimed (%d of %d allowed retries used); starting it again.", interrupted, retries))
			l.st.Interrupted = interrupted
			if l.declaresOutputs() {
				l.dropOutputsFile(l.outputsKey(spot)) // what the interrupted task may have uploaded
			}
			l.st.Spot, l.st.LogEvents = spot+1, 0
			l.logs = logCopier{}
			if out := l.checkpoint(); out != nil {
				return *out
			}
			continue
		}
		// The code exited 0.
		if out := l.settleKept(); out != nil {
			return *out
		}
		kept, out := l.confirmKept()
		if out != nil {
			return *out
		}
		if cache != nil {
			if out := cache.store(kept); out != nil {
				return *out
			}
		}
		if l.declaresOutputs() {
			if out := l.collectOutputs(spot); out != nil {
				return *out
			}
		}
		l.res.ExitStatus = verdict.exit
		l.res.Kept = append([]string(nil), l.keep...)
		l.res.KeptOutputs = kept
		l.env.Log("ok", "The code finished and its kept paths are in the workspace.")
		return l.succeeded()
	}
}

func times(n int) string {
	if n == 1 {
		return "time"
	}
	return "times"
}

func (l *leg) succeeded() queue.Outcome {
	out := queue.Outcome{State: "succeeded", Outputs: l.outputs}
	out.Result, _ = json.Marshal(l.res)
	return out
}

// confirmKept checks that every kept entry is in the workspace and returns
// each as it is now: its ETag, version and size are what readers of the output
// are held to.
func (l *leg) confirmKept() ([]KeptOutput, *queue.Outcome) {
	kept := make([]KeptOutput, 0, len(l.keep))
	for _, keep := range l.keep {
		entry, err := l.ws.Stat(l.ctx, keep)
		if err != nil {
			var missing *workspace.ErrNotWritten
			if errors.As(err, &missing) {
				l.env.Log("error", "The code finished, but "+keep+" is not in the workspace.")
				out := end("failed", "the code finished but did not produce "+keep, "")
				return nil, &out
			}
			l.env.Log("error", "The workspace could not be read ("+codeOf(err)+").")
			out := end("unknown", "could not check that "+keep+" is in the workspace", resolve.ErrorDetail("the workspace", err))
			return nil, &out
		}
		kept = append(kept, KeptOutput{Path: keep, Kind: string(entry.Kind), ETag: entry.ETag, VersionID: entry.VersionID, Size: entry.Size})
	}
	return kept, nil
}

func (l *leg) checkpoint() *queue.Outcome {
	if err := l.env.Checkpoint(l.ctx, l.st); err != nil {
		l.env.Log("error", "Progress could not be saved.")
		out := end("unknown", "could not save progress", resolve.ErrorDetail("saving progress", err))
		return &out
	}
	return nil
}

// ---- errors ----------------------------------------------------------------------

func codeOf(err error) string {
	if code := resolve.ErrorCode(err); code != "" {
		return code
	}
	return "RequestFailed"
}

// isRefusal reports whether err is an HTTP 4xx answer, which means AWS looked
// at the request and said no. ECS answers a throttle with a 400, which is not a
// refusal of the request.
func isRefusal(err error) bool {
	if isThrottle(err) {
		return false
	}
	var response *awshttp.ResponseError
	if !errors.As(err, &response) {
		return false
	}
	status := response.HTTPStatusCode()
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout
}

// ---- helpers for names -------------------------------------------------------------

// startedBy is the deterministic tag of the task of one Spot attempt of a leg.
// ECS allows 128 letters, digits, hyphens, slashes and underscores.
// A leg keeps its id when its step is tried again, so from the second try on the
// try number is part of the tag: try 2 must never adopt the stopped task of try 1.
// Try 1 keeps the plain name, so a leg in flight during an upgrade finds its task.
// A task of another executor (see Task) has its phase between the leg and the
// Spot attempt; run-code's own tags stay as they were.
func startedBy(runID, legID int64, phase string, try, spot int) string {
	by := "yd-rc-" + strconv.FormatInt(runID, 10) + "-" + strconv.FormatInt(legID, 10)
	if phase != "" {
		by += "-" + phase
	}
	by += "-" + strconv.Itoa(spot)
	if try > 1 {
		by += "-t" + strconv.Itoa(try)
	}
	return by
}

// tryTag is appended to the operation keys and storage names of a leg: empty for
// the first try, ":t<n>" for a retried one.
func (l *leg) tryTag() string {
	tag := ""
	if l.phase != "" {
		tag = ":" + l.phase
	}
	if l.task.Leg.Try > 1 {
		tag += ":t" + strconv.Itoa(l.task.Leg.Try)
	}
	return tag
}

// ownsOp says an operation of the leg is one this leg's phase made: one of
// the three task operations, with the phase as a segment of its key.
func (l *leg) ownsOp(name, key string) bool {
	switch name {
	case opRunTask, opStopTask, opRegisterTask:
	default:
		return false
	}
	return slices.Contains(strings.Split(key, ":")[1:], l.phase)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
