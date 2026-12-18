package eksaction

// The leg machinery both executors share: the plan, the approval, the change
// through Env.Do, the adoption of an earlier attempt's update and the wait.
//
// Every change goes through Env.Do under a name that is not "update-service"
// or "put-config", so a run of these steps is not offered a Restore. A change
// that may have been applied never ends a leg "failed" (its locks would be
// released). Log lines and outcomes name AWS failures by error code and request
// id; AWS error messages are not copied.
//
// IAM actions called: eks:DescribeNodegroup, eks:DescribeAddon,
// eks:ListUpdates, eks:DescribeUpdate, eks:UpdateNodegroupVersion,
// eks:UpdateNodegroupConfig and eks:UpdateAddon.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	// readFailureLimit is how long reads may fail in a row before the outcome is unknown.
	readFailureLimit = 2 * time.Minute
	// updateClockSkew lets an adopted update have been created a little before
	// the operation was recorded, as clocks differ.
	updateClockSkew = time.Minute
	// approvalKey names the leg's one approval request.
	approvalKey = "update"
)

// Default timeouts of the wait for the update, per executor.
const (
	nodegroupTimeout = time.Hour
	addonTimeout     = 20 * time.Minute
)

// Clock lets tests run the waits without real time.
type Clock = taskleg.Clock

// Deps are what the executors need from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an
	// account. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// Clients builds the AWS clients; nil means NewClients(cfg, Options).
	Clients func(cfg aws.Config) Clients
	Options awsx.Options
	// PollEvery is how often the update is read; default 15s.
	PollEvery time.Duration
	// DefaultTimeout is the wait's bound when the step names none; 0 means 1h
	// for eks-nodegroup and 20m for eks-addon.
	DefaultTimeout time.Duration
	Clock          Clock // nil means real time
	// Approvals decides the steps that name approve; nil fails such a step
	// before anything is changed.
	Approvals approval.Waiter
}

// Result is the leg's result.
type Result struct {
	UpdateID string `json:"update_id"`
	Status   string `json:"status"`
}

type executor struct {
	d    Deps
	kind string
}

// NewNodegroup returns the "eks-nodegroup" executor.
func NewNodegroup(d Deps) runner.Executor {
	return newExecutor(d, spec.ActionEKSNodegroup, nodegroupTimeout)
}

// NewAddon returns the "eks-addon" executor.
func NewAddon(d Deps) runner.Executor { return newExecutor(d, spec.ActionEKSAddon, addonTimeout) }

func newExecutor(d Deps, kind string, timeout time.Duration) runner.Executor {
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config) Clients { return NewClients(cfg, options) }
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 15 * time.Second
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = timeout
	}
	if d.Clock == nil {
		d.Clock = taskleg.RealClock()
	}
	return &executor{d: d, kind: kind}
}

// live is what the cluster shows now about the node group or add-on.
type live struct {
	// status is the EKS status; usable says a change may start from it.
	status string
	usable bool
	// inPlace says the targets are already in place.
	inPlace bool
	// version is the add-on's version.
	version string
	// lines say from -> to for the approval's summary.
	lines []string
}

// target is what differs between the two executors.
type target struct {
	// label names the resource, for example "node group workers of cluster prod-1".
	label string
	// name is the node group's or add-on's name.
	name string
	// opName and changeAPI name the change in the operations and the log.
	opName, changeAPI string
	updateType        ekstypes.UpdateType
	intent            any
	title             string
	nodegroup         bool
	read              func(ctx context.Context) (live, error)
	// start asks for the update and returns its id.
	// token is the call's ClientRequestToken, see requestToken.
	start func(ctx context.Context, token string) (string, error)
	// ready, when set, is asked once the update succeeded: the add-on must be
	// ACTIVE at its version. what says what it still waits for.
	ready func(ctx context.Context) (done bool, what string, err error)
	// outputs are the step's outputs; updateID is "" when nothing was changed.
	outputs func(updateID string, changed bool, l live) map[string]string
}

// leg is one execution of the step for one service.
type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	plan    manifest.PlannedEKS
	cl      Clients
	t       target
	ops     []store.Op
	timeout time.Duration
	// pending holds the key an earlier attempt left intended and this attempt
	// has not yet reconciled against AWS.
	pending      map[string]bool
	cancelLogged bool
	// started is when the change is about to be made, after any approval;
	// timeout counts from it.
	started  time.Time
	updateID string
	lastOp   store.Op
	liveNow  live
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: x.d.DefaultTimeout, pending: map[string]bool{}, started: x.d.Clock.Now()}
	if task.Step != nil && task.Step.Timeout > 0 {
		l.timeout = task.Step.Timeout
	}
	eksPlan, ok := l.readPlan()
	if !ok || eksPlan.Region == "" || eksPlan.Cluster == "" || !l.buildTarget(eksPlan) {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	l.plan = eksPlan
	step := stepParameters(task.Run.JobSnapshot, task.Step.Name)
	asks := step.Approvers != nil && !step.Approvers.Empty()
	if asks && x.d.Approvals == nil {
		env.Log("error", "There is no approval engine on this runner.")
		return l.end("failed", "no approval engine on this runner", "nothing was changed; this step asks for an approval")
	}

	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	l.ops = ops
	key := l.key()
	earlier := false
	for _, op := range ops {
		if strings.HasPrefix(op.Key, key) && op.State == "intended" {
			l.pending[key] = true
		}
		if strings.HasPrefix(op.Key, key) && (op.State == "intended" || op.State == "done") {
			earlier = true
		}
	}

	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, l.plan.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)

	if !earlier {
		// An earlier attempt's change was approved and may be under way: only
		// when there is none is the state read to decide whether to start one.
		now, out := l.gate()
		if out != nil {
			return *out
		}
		if len(ops) == 0 && env.CancelRequested(ctx) {
			env.Log("warn", "Cancelled before anything was changed.")
			return l.end("cancelled", "cancelled before the update was made", "")
		}
		if asks {
			verdict := taskleg.Approve(ctx, env, taskleg.ApprovalDeps{Waiter: x.d.Approvals, Clock: x.d.Clock, PollEvery: x.d.PollEvery},
				approval.Leg{RunID: task.Run.ID, LegID: task.Leg.ID},
				approval.Request{Key: approvalKey, From: *step.Approvers, Expires: l.plan.ApprovalTimeout, Title: l.t.title, Summary: strings.Join(now.lines, "\n")},
				nil, "the update")
			if !verdict.Approved {
				return verdict.Outcome
			}
			// The approval may have taken long: the node group or add-on may
			// have changed meanwhile, so the gate is run again.
			if _, out := l.gate(); out != nil {
				return *out
			}
		}
	}

	// The timeout covers the change and the wait for it, not the approval.
	l.started = x.d.Clock.Now()
	if out := l.change(); out != nil {
		return *out
	}
	if l.updateID == "" {
		var result struct {
			UpdateID string `json:"update_id"`
		}
		_ = json.Unmarshal(l.lastOp.Result, &result)
		l.updateID = result.UpdateID
	}
	if l.updateID == "" {
		env.Log("error", "The update that was started could not be identified.")
		return l.end("unknown", "could not identify the update of the "+l.t.label, "")
	}
	return l.wait()
}

// gate reads the live state and ends the leg when a change may not or need not
// be made: the resource is not usable (failed, nothing changed) or the targets
// are already in place (succeeded, nothing changed). A nil outcome says go on.
func (l *leg) gate() (live, *queue.Outcome) {
	now, out := l.readLive()
	if out != nil {
		return live{}, out
	}
	l.liveNow = now
	switch {
	case !now.usable:
		short := fmt.Sprintf("%s is %s, not ACTIVE", l.t.label, now.status)
		l.env.Log("error", short+"; nothing was changed.")
		return now, l.stopped("failed", short, "nothing was changed")
	case now.inPlace:
		l.env.Log("ok", fmt.Sprintf("The %s is already as the step wants it; nothing was changed.", l.t.label))
		done := l.succeed("", false, "Successful")
		return now, &done
	}
	return now, nil
}

// stepParameters reads the step from the run's job snapshot; the zero step
// when it cannot be found.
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

func (l *leg) readPlan() (manifest.PlannedEKS, bool) {
	if l.task.Step == nil {
		return manifest.PlannedEKS{}, false
	}
	plan, ok := manifest.StepPlanOf(l.task.Run.Manifest, l.task.Leg.Service, l.task.Step.Name)
	if !ok || plan.Unreadable || plan.EKS == nil {
		return manifest.PlannedEKS{}, false
	}
	return *plan.EKS, true
}

// --- reads --------------------------------------------------------------------------

// callContext bounds one AWS call, so a stalled connection cannot hold the leg.
func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

// readLive reads the node group or add-on; a throttled read is asked again.
func (l *leg) readLive() (live, *queue.Outcome) {
	var now live
	err := resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) error {
		var err error
		now, err = l.t.read(ctx)
		return err
	})
	if err != nil {
		return live{}, l.readFailed("state of the "+l.t.label, l.describeAPI(), err)
	}
	return now, nil
}

func (l *leg) describeAPI() string {
	if l.t.nodegroup {
		return "eks:DescribeNodegroup"
	}
	return "eks:DescribeAddon"
}

// scope names the node group or add-on in the calls about its updates.
func (l *leg) scope() (nodegroup, addon *string) {
	if l.t.nodegroup {
		return aws.String(l.t.name), nil
	}
	return nil, aws.String(l.t.name)
}

func (l *leg) describeUpdate(ctx context.Context, id string) (*ekstypes.Update, error) {
	nodegroup, addon := l.scope()
	out, err := l.cl.EKS.DescribeUpdate(ctx, &eks.DescribeUpdateInput{Name: aws.String(l.plan.Cluster), UpdateId: aws.String(id), NodegroupName: nodegroup, AddonName: addon})
	if err != nil {
		return nil, err
	}
	if out.Update == nil {
		return nil, errors.New("the answer had no update")
	}
	return out.Update, nil
}

// findUpdate looks for an update of the target's type created at or after
// since: the one an interrupted earlier attempt started. The latest wins.
func (l *leg) findUpdate(since time.Time) (id string, found bool, err error) {
	nodegroup, addon := l.scope()
	var best time.Time
	var token *string
	for {
		callCtx, cancel := l.callContext()
		page, err := l.cl.EKS.ListUpdates(callCtx, &eks.ListUpdatesInput{Name: aws.String(l.plan.Cluster), NodegroupName: nodegroup, AddonName: addon, NextToken: token})
		cancel()
		if err != nil {
			return "", false, err
		}
		for _, candidate := range page.UpdateIds {
			callCtx, cancel := l.callContext()
			update, err := l.describeUpdate(callCtx, candidate)
			cancel()
			if err != nil {
				return "", false, err
			}
			if update.Type != l.t.updateType || update.CreatedAt == nil || update.CreatedAt.Before(since) {
				continue
			}
			if !found || update.CreatedAt.After(best) {
				id, best, found = candidate, *update.CreatedAt, true
			}
		}
		if page.NextToken == nil || aws.ToString(page.NextToken) == "" {
			return id, found, nil
		}
		token = page.NextToken
	}
}

// --- the change -----------------------------------------------------------------------

// key is the key of the change, the same on every attempt.
func (l *leg) key() string {
	return l.t.opName + ":" + strconv.FormatInt(l.task.Leg.ID, 10) + ":" + l.plan.Cluster + "/" + l.t.name
}

// requestToken is the ClientRequestToken of the call made under an Env.Do key:
// the same for the same run, leg and key, so EKS answers a repeat of one
// request with the update it started instead of starting a second. A call under
// a new key (:throttle-N, :retry-N) is a new request: it is made once the live
// state still lacks the change, and a stale answer to the old token would be
// wrong then. It is 32 hex characters, well inside what EKS accepts.
func (l *leg) requestToken(key string) string {
	sum := sha256.Sum256([]byte(strconv.FormatInt(l.task.Run.ID, 10) + "/" + strconv.FormatInt(l.task.Leg.ID, 10) + "/" + key))
	return hex.EncodeToString(sum[:16])
}

// opTime is when the change was first recorded (under any of its keys), or the
// start of this leg when it was not.
func (l *leg) opTime() time.Time {
	key := l.key()
	var first time.Time
	for _, op := range l.ops {
		if strings.HasPrefix(op.Key, key) && (first.IsZero() || op.At.Before(first)) {
			first = op.At
		}
	}
	if first.IsZero() {
		return l.started
	}
	return first
}

// change makes the update, or adopts the one an earlier attempt started.
func (l *leg) change() *queue.Outcome {
	needed := func() (bool, error) {
		since := l.opTime().Add(-updateClockSkew)
		var id string
		var found bool
		err := resolve.Retry(l.ctx, 4, time.Second, func(context.Context) (err error) {
			id, found, err = l.findUpdate(since)
			return err
		})
		if err != nil {
			return false, err
		}
		if found {
			l.updateID = id
			return false, nil
		}
		var now live
		err = resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) (err error) {
			now, err = l.t.read(ctx)
			return err
		})
		if err != nil {
			return false, err
		}
		return !now.usable || !now.inPlace, nil
	}
	return l.ensure("update of the "+l.t.label, l.t.changeAPI, needed, func(ctx context.Context, token string) (any, error) {
		id, err := l.t.start(ctx, token)
		if err != nil {
			return nil, err
		}
		l.updateID = id
		return map[string]string{"update_id": id}, nil
	})
}

// --- waiting --------------------------------------------------------------------------

// wait polls the update until it ends or the timeout passes.
func (l *leg) wait() queue.Outcome {
	clock := l.x.d.Clock
	var failingSince time.Time
	failing := false
	for {
		if l.ctx.Err() != nil {
			return l.interrupted()
		}
		l.noteCancel()
		callCtx, cancel := l.callContext()
		update, err := l.describeUpdate(callCtx, l.updateID)
		cancel()
		var still string
		if err == nil {
			switch update.Status {
			case ekstypes.UpdateStatusSuccessful:
				if l.t.ready == nil {
					return l.succeed(l.updateID, true, string(update.Status))
				}
				callCtx, cancel := l.callContext()
				var done bool
				done, still, err = l.t.ready(callCtx)
				cancel()
				if err == nil && done {
					return l.succeed(l.updateID, true, string(update.Status))
				}
				if err == nil {
					still = "the " + l.t.label + " was still " + still
				}
			case ekstypes.UpdateStatusFailed, ekstypes.UpdateStatusCancelled:
				short := fmt.Sprintf("the update %s ended %s", l.updateID, update.Status)
				detail := errorCodes(update)
				l.env.Log("error", short+": "+detail)
				return l.end("failed", short, detail)
			default:
				still = fmt.Sprintf("the update %s was still %s", l.updateID, update.Status)
			}
		}
		switch {
		case err != nil && l.ctx.Err() != nil:
			return l.interrupted()
		case err != nil:
			if !failing {
				failing, failingSince = true, clock.Now()
				l.env.Log("warn", fmt.Sprintf("The update could not be read (%s); trying again.", codeOf(err)))
			}
			if clock.Now().Sub(failingSince) >= readFailureLimit {
				l.env.Log("error", "The update could not be read for "+readFailureLimit.String()+"; the outcome is not known.")
				return l.end("unknown", "could not read the update for "+readFailureLimit.String(), resolve.ErrorDetail("eks:DescribeUpdate", err))
			}
		default:
			failing = false
			if clock.Now().Sub(l.started) > l.timeout {
				short := fmt.Sprintf("%s after %s", still, l.timeout)
				l.env.Log("error", short)
				return l.end("failed", short, "")
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return l.interrupted()
		}
	}
}

// errorCodes lists the error codes of a failed update; their messages are not copied.
func errorCodes(update *ekstypes.Update) string {
	var codes []string
	for _, detail := range update.Errors {
		if code := string(detail.ErrorCode); code != "" && !slices.Contains(codes, code) {
			codes = append(codes, code)
		}
	}
	if len(codes) == 0 {
		return "the update gave no error code"
	}
	return "error codes: " + strings.Join(codes, ", ")
}

func (l *leg) succeed(updateID string, changed bool, status string) queue.Outcome {
	out := l.end("succeeded", "", "")
	out.Outputs = l.t.outputs(updateID, changed, l.liveNow)
	out.Result, _ = json.Marshal(Result{UpdateID: updateID, Status: status})
	return out
}

// --- changes through Env.Do ---------------------------------------------------------

// attempt is one call of Env.Do.
type attempt struct {
	err    error // from Do
	fnRan  bool
	fnErr  error // what fn returned, nil on success
	refuse bool  // fnErr is a definite refusal
	// throttled: AWS turned the call away before acting on it, and the change
	// is safe to ask for again.
	throttled bool
	op        store.Op
}

// once makes one change through Env.Do. call is the AWS call; it runs under the
// per-call timeout.
func (l *leg) once(key string, intent any, call func(ctx context.Context, token string) (any, error)) attempt {
	var a attempt
	op, err := l.env.Do(l.ctx, l.t.opName, key, intent, func() (any, error) {
		a.fnRan = true
		callCtx, cancel := l.callContext()
		defer cancel()
		result, err := call(callCtx, l.requestToken(key))
		if err != nil {
			return nil, l.classify(&a, err)
		}
		return result, nil
	})
	a.err, a.op = err, op
	if a.refuse && l.ctx.Err() != nil {
		a.refuse = false
	}
	return a
}

// classify marks a call's error as throttled, a refusal (HTTP 4xx: AWS looked
// at the request and said no) or wraps it as maybe applied.
func (l *leg) classify(a *attempt, err error) error {
	if isThrottle(err) {
		// A throttled call was rejected before anything happened. The operation
		// is recorded failed under this key, and the next try uses a new one.
		a.throttled = true
		a.fnErr = fmt.Errorf("%s%w", throttleMarker, err)
		return a.fnErr
	}
	if isRefusal(err) {
		a.fnErr, a.refuse = err, true
		return err
	}
	a.fnErr = fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
	return a.fnErr
}

// isRefusal reports whether err is an HTTP 4xx answer that is not a request to
// slow down.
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

// isThrottle reports whether err is AWS asking the caller to slow down. The
// codes are the AWS SDK's own list.
func isThrottle(err error) bool {
	_, throttled := retry.DefaultThrottleErrorCodes[resolve.ErrorCode(err)]
	return throttled
}

// refused turns a failed attempt into an outcome; nil means it went through.
func (l *leg) refused(a attempt, label, api string) *queue.Outcome {
	switch {
	case a.err == nil:
		return nil
	case errors.Is(a.err, runner.ErrPreviouslyFailed):
		l.env.Log("error", fmt.Sprintf("An earlier attempt's %s was refused and is not repeated.", label))
		return l.stopped("failed", fmt.Sprintf("an earlier attempt's %s was refused", label), "")
	case a.refuse:
		code := codeOf(a.fnErr)
		l.env.Log("error", fmt.Sprintf("%s was refused (%s).", api, code))
		return l.stopped("failed", code+" on "+api, resolve.ErrorDetail(api, a.fnErr))
	case !a.fnRan:
		l.env.Log("error", fmt.Sprintf("The %s could not be recorded.", label))
		return l.stopped("unknown", "could not record the "+label, resolve.ErrorDetail("recording the "+label, a.err))
	default:
		l.env.Log("error", fmt.Sprintf("It is not known whether the %s went through.", label))
		return l.stopped("unknown", "could not confirm the "+label, resolve.ErrorDetail(api, a.err))
	}
}

// ensure makes the change once. needed looks for the update an interrupted
// attempt started (adopting it) and says whether the change is still to be
// made; it is asked first when an earlier attempt left the change intended,
// and again when a key turns out ambiguous.
func (l *leg) ensure(label, api string, needed func() (bool, error), call func(ctx context.Context, token string) (any, error)) *queue.Outcome {
	key := l.key()
	if l.pending[key] {
		todo, err := needed()
		if err != nil {
			return l.readFailed(label, "eks:ListUpdates", err)
		}
		delete(l.pending, key)
		if !todo {
			l.env.Log("ok", "An earlier attempt's "+label+" is under way; taking it over.")
			return nil
		}
	}
	a, adopted, out := l.persist(key, needed, call, label, api)
	if out != nil {
		return out
	}
	if adopted {
		return nil
	}
	if errors.Is(a.err, runner.ErrAmbiguous) {
		todo, err := needed()
		if err != nil {
			return l.readFailed("interrupted "+label, "eks:ListUpdates", err)
		}
		delete(l.pending, key)
		if !todo {
			l.env.Log("ok", "An earlier attempt's "+label+" is under way; taking it over.")
			return nil
		}
		a, adopted, out = l.persist(fmt.Sprintf("%s:retry-%d", key, l.task.Leg.Attempt), needed, call, label, api)
		if out != nil {
			return out
		}
		if adopted {
			return nil
		}
	}
	if out := l.refused(a, label, api); out != nil {
		return out
	}
	delete(l.pending, key)
	l.lastOp = a.op
	if a.fnRan {
		l.env.Log("info", "Done: "+label+".")
	} else {
		l.env.Log("info", "An earlier attempt did the "+label+".")
	}
	return nil
}

// throttleMarker starts the text of an operation recorded as failed because
// AWS throttled the call, so a later attempt can tell it from a refusal.
const throttleMarker = "yumdrake-throttled: "

// throttledBefore says whether an operation was recorded failed by a throttle.
func throttledBefore(op store.Op) bool {
	var recorded struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(op.Result, &recorded) == nil && strings.HasPrefix(recorded.Error, throttleMarker)
}

// maxEarlierTries bounds how many earlier failed keys the change walks past.
const maxEarlierTries = 50

// persist makes the call under key. A throttled call is asked for again under
// a new key after a pause, once needed() has confirmed the change is still to
// be made. adopted says an update was found instead (needed() set it).
func (l *leg) persist(key string, needed func() (bool, error), call func(ctx context.Context, token string) (any, error), label, api string) (a attempt, adopted bool, out *queue.Outcome) {
	clock := l.x.d.Clock
	for try := 1; ; try++ {
		tryKey := key
		if try > 1 {
			tryKey = fmt.Sprintf("%s:throttle-%d", key, try)
		}
		a = l.once(tryKey, l.t.intent, call)
		if errors.Is(a.err, runner.ErrPreviouslyFailed) && throttledBefore(a.op) && try < maxEarlierTries {
			continue // an earlier attempt's try was throttled: ask under the next key
		}
		if !a.throttled {
			return a, false, nil
		}
		expired := clock.Now().Sub(l.started) > l.timeout
		if !expired {
			l.env.Log("warn", fmt.Sprintf("%s was throttled; trying again.", api))
			if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
				return a, false, l.stopped("unknown", "stopped while waiting to repeat the "+label, "")
			}
			if len(l.ops) == 0 && l.env.CancelRequested(l.ctx) {
				l.env.Log("warn", "Cancelled before anything was changed.")
				return a, false, l.stopped("cancelled", "cancelled before the update was made", "")
			}
		}
		todo, err := needed()
		switch {
		case err != nil && expired:
			l.env.Log("error", fmt.Sprintf("%s was throttled for %s and the state could not be read.", api, l.timeout))
			return a, false, l.stopped("unknown", "could not confirm the "+label, resolve.ErrorDetail(api, err))
		case err != nil:
			return a, false, l.readFailed(label, api, err)
		case !todo:
			l.env.Log("ok", "The "+label+" is in place.")
			return a, true, nil
		case expired:
			l.env.Log("error", fmt.Sprintf("%s was throttled for %s.", api, l.timeout))
			return a, false, l.stopped("failed", fmt.Sprintf("%s was throttled for %s, so the %s was not made", codeOf(a.fnErr), l.timeout, label), resolve.ErrorDetail(api, a.fnErr))
		}
	}
}

func (l *leg) readFailed(what, api string, err error) *queue.Outcome {
	code := codeOf(err)
	l.env.Log("error", fmt.Sprintf("The %s could not be read (%s).", what, code))
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	return l.stopped(state, "could not read the "+what+": "+code, resolve.ErrorDetail(api, err))
}

// --- helpers ----------------------------------------------------------------------

// noteCancel logs once that a cancel was asked for; it changes nothing.
func (l *leg) noteCancel() {
	if l.cancelLogged || !l.env.CancelRequested(l.ctx) {
		return
	}
	l.cancelLogged = true
	l.env.Log("warn", "a cancel was requested; EKS updates cannot be cancelled; waiting so the outcome is known")
}

func codeOf(err error) string {
	if code := resolve.ErrorCode(err); code != "" {
		return code
	}
	return "RequestFailed"
}

func (l *leg) stopped(state, short, detail string) *queue.Outcome {
	out := l.end(state, short, detail)
	return &out
}

// end builds the outcome. A failure that leaves an earlier attempt's change
// unresolved is reported unknown: failing would release the run's locks over a
// change that may be in place.
func (l *leg) end(state, short, detail string) queue.Outcome {
	if state == "failed" && len(l.pending) > 0 {
		state = "unknown"
	}
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

func (l *leg) interrupted() queue.Outcome {
	l.env.Log("warn", "Stopped while waiting; the outcome is not known.")
	return l.end("unknown", "stopped while waiting for the update", "")
}
