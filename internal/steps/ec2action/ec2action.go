// Package ec2action is the "ec2-action" step: start, stop or reboot the EC2
// instances that the service's ec2 tags select.
//
// The plan pinned the instances by id. The executor acts only on that set: when
// a fresh listing by the same tags differs, the leg fails ("changed since
// planning") and calls nothing. Every change goes through Env.Do under a name
// that is not "update-service" or "put-config", so a run of these steps is not
// offered a Restore. After a crash the executor finds out what happened by
// asking AWS: stop and start are made again only when the live state still
// lacks them, and a reboot, which leaves no state to look for, is never made
// twice (the leg waits for the status checks instead). A change that may have
// been applied never ends a leg "failed" (its locks would be released).
//
// Log lines and outcomes name AWS failures by error code and request id; AWS
// error messages are not copied.
//
// IAM actions called: ec2:DescribeInstances, ec2:DescribeInstanceStatus,
// ec2:StartInstances, ec2:StopInstances and ec2:RebootInstances.
package ec2action

import (
	"context"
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
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Operation names. None of them is "update-service" or "put-config".
const (
	opStop   = "stop-instances"
	opStart  = "start-instances"
	opReboot = "reboot-instances"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	// rebootMinimumWait is how long a reboot must have been under way before
	// ok status checks count: they lag behind the reboot.
	rebootMinimumWait = 30 * time.Second
	// readFailureLimit is how long reads may fail in a row before the outcome is unknown.
	readFailureLimit = 2 * time.Minute
)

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

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an
	// account. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// Clients builds the AWS clients; nil means NewClients(cfg, Options).
	Clients        func(cfg aws.Config) Clients
	Options        awsx.Options
	PollEvery      time.Duration // default 5s
	DefaultTimeout time.Duration // default 15m
	Clock          Clock         // nil means real time
}

// Result is the leg's result.
type Result struct {
	Instances int `json:"instances"`
}

type executor struct{ d Deps }

// New returns the "ec2-action" executor.
func New(d Deps) runner.Executor {
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config) Clients { return NewClients(cfg, options) }
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = 15 * time.Minute
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	return &executor{d: d}
}

// leg is one execution of the step for one service.
type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	plan    manifest.StepPlan
	cl      Clients
	ops     []store.Op
	timeout time.Duration
	ids     []string // the pinned instance ids
	// pending names the operations an earlier attempt left intended and this
	// attempt has not yet reconciled against AWS.
	pending      map[string]bool
	cancelLogged bool
	// started is when the leg began; timeout counts from it for the throttle
	// backoff and the wait alike.
	started time.Time
	// changed is set once a change of this attempt went through.
	changed bool
	// rebootedAt is when this attempt's reboot step finished.
	rebootedAt time.Time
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

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: x.d.DefaultTimeout, pending: map[string]bool{}, started: x.d.Clock.Now()}
	if task.Step != nil && task.Step.Timeout > 0 {
		l.timeout = task.Step.Timeout
	}
	if !l.readPlan() || l.plan.Unreadable || l.plan.Region == "" || len(l.plan.Instances) == 0 {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	for _, instance := range l.plan.Instances {
		l.ids = append(l.ids, instance.ID)
	}
	sort.Strings(l.ids)
	if !slices.Contains([]string{"start", "stop", "reboot"}, l.plan.Do) {
		env.Log("error", "The step's plan names no action this runner knows.")
		return l.end("failed", "the step's plan names no action this runner knows", "")
	}

	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	l.ops = ops
	for _, op := range ops {
		if op.State == "intended" {
			l.pending[op.Name] = true
		}
	}
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the instances were changed", "")
	}

	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, l.plan.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)

	// The instances the tags select now must be the instances the plan pinned.
	live, err := l.find()
	if err != nil {
		return *l.readFailed("listing of the instances", "ec2:DescribeInstances", err)
	}
	if got := idsOf(live); !slices.Equal(got, l.ids) {
		short := fmt.Sprintf("the instances changed since planning: %d found, %d planned", len(got), len(l.ids))
		env.Log("error", short+"; nothing was changed.")
		return l.end("failed", short, "nothing was changed")
	}
	return l.act(live)
}

func (l *leg) readPlan() bool {
	if l.task.Step == nil {
		return false
	}
	var m manifest.Manifest
	if json.Unmarshal(l.task.Run.Manifest, &m) != nil {
		return false
	}
	for _, service := range m.Services {
		if service.Name != l.task.Leg.Service {
			continue
		}
		for _, step := range service.Steps {
			if step.Name == l.task.Step.Name {
				l.plan = step
				return true
			}
		}
	}
	return false
}

func idsOf(instances []manifest.PinnedInstance) []string {
	ids := make([]string, len(instances))
	for i, instance := range instances {
		ids[i] = instance.ID
	}
	sort.Strings(ids)
	return ids
}

// callContext bounds one AWS call, so a stalled connection cannot hold the leg.
func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

// find lists the instances the plan's tags select now.
func (l *leg) find() (found []manifest.PinnedInstance, err error) {
	// A throttled read is asked again; it says nothing about the instances.
	err = resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) error {
		found, err = resolve.FindInstances(ctx, l.cl.EC2, spec.TagSelector{Region: l.plan.Region, Tags: l.plan.Tags})
		return err
	})
	return found, err
}

// states reads the pinned instances by id: their state names, terminated ones
// included.
func (l *leg) states() (map[string]string, error) {
	states := make(map[string]string, len(l.ids))
	var token *string
	for {
		callCtx, cancel := l.callContext()
		page, err := l.cl.EC2.DescribeInstances(callCtx, &ec2.DescribeInstancesInput{InstanceIds: l.ids, NextToken: token})
		cancel()
		if err != nil {
			return nil, err
		}
		for _, reservation := range page.Reservations {
			for _, instance := range reservation.Instances {
				if instance.State != nil {
					states[aws.ToString(instance.InstanceId)] = string(instance.State.Name)
				}
			}
		}
		if page.NextToken == nil || aws.ToString(page.NextToken) == "" {
			return states, nil
		}
		token = page.NextToken
	}
}

// statesNow is states for the reads that decide whether a change is still to be
// made; a throttled one is asked again.
func (l *leg) statesNow() (states map[string]string, err error) {
	err = resolve.Retry(l.ctx, 4, time.Second, func(context.Context) error {
		states, err = l.states()
		return err
	})
	return states, err
}

// checksOK returns the ids whose instance and system status checks are ok.
func (l *leg) checksOK() (map[string]bool, error) {
	ok := make(map[string]bool, len(l.ids))
	var token *string
	for {
		callCtx, cancel := l.callContext()
		page, err := l.cl.EC2.DescribeInstanceStatus(callCtx, &ec2.DescribeInstanceStatusInput{
			InstanceIds: l.ids, IncludeAllInstances: aws.Bool(true), NextToken: token,
		})
		cancel()
		if err != nil {
			return nil, err
		}
		for _, status := range page.InstanceStatuses {
			if status.InstanceStatus != nil && status.SystemStatus != nil &&
				status.InstanceStatus.Status == ec2types.SummaryStatusOk && status.SystemStatus.Status == ec2types.SummaryStatusOk {
				ok[aws.ToString(status.InstanceId)] = true
			}
		}
		if page.NextToken == nil || aws.ToString(page.NextToken) == "" {
			return ok, nil
		}
		token = page.NextToken
	}
}

// act makes the change for the plan's action and waits for its outcome.
func (l *leg) act(live []manifest.PinnedInstance) queue.Outcome {
	var res Result
	res.Instances = len(l.ids)
	switch l.plan.Do {
	case "stop":
		if out := l.change(opStop, "stopping of the instances", "ec2:StopInstances", live, func(state string) bool { return state != "stopped" && state != "stopping" }); out != nil {
			return *out
		}
	case "start":
		if out := l.change(opStart, "starting of the instances", "ec2:StartInstances", live, func(state string) bool { return state != "running" && state != "pending" }); out != nil {
			return *out
		}
	case "reboot":
		for _, instance := range live {
			if instance.State != "running" {
				short := fmt.Sprintf("%s is %s, not running: nothing was rebooted", instance.ID, instance.State)
				l.env.Log("error", short)
				return l.end("failed", short, "")
			}
		}
		if out := l.reboot(); out != nil {
			return *out
		}
	}
	return l.wait(res)
}

// toChange lists the pinned ids whose state needs the change.
func (l *leg) toChange(states map[string]string, needs func(state string) bool) []string {
	var ids []string
	for _, id := range l.ids {
		if needs(states[id]) {
			ids = append(ids, id)
		}
	}
	return ids
}

// change stops or starts the instances that are not yet there. needs says
// whether an instance in a given state still needs the call.
func (l *leg) change(op, label, api string, live []manifest.PinnedInstance, needs func(state string) bool) *queue.Outcome {
	initial := make(map[string]string, len(live))
	for _, instance := range live {
		initial[instance.ID] = instance.State
	}
	if len(l.toChange(initial, needs)) == 0 && !l.pending[op] {
		l.env.Log("ok", "Every instance is already "+map[string]string{opStop: "stopped or stopping", opStart: "running or starting"}[op]+"; nothing was changed.")
		return nil
	}
	var ids []string
	call := func(ctx context.Context) (any, error) {
		var err error
		switch op {
		case opStop:
			_, err = l.cl.EC2.StopInstances(ctx, &ec2.StopInstancesInput{InstanceIds: ids})
		default:
			_, err = l.cl.EC2.StartInstances(ctx, &ec2.StartInstancesInput{InstanceIds: ids})
		}
		return map[string]int{"instances": len(ids)}, err
	}
	needed := func() (bool, error) {
		states, err := l.statesNow()
		if err != nil {
			return false, err
		}
		ids = l.toChange(states, needs)
		return len(ids) > 0, nil
	}
	if len(l.ops) == 0 && l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before anything was changed.")
		out := l.end("cancelled", "cancelled before the instances were changed", "")
		return &out
	}
	return l.ensure(op, label, api, map[string]any{"instances": l.ids}, true, needed, call)
}

// reboot reboots every instance once. An earlier attempt's reboot that may have
// gone through is never repeated: a reboot leaves no state to look for, so only
// the wait for the status checks follows.
func (l *leg) reboot() *queue.Outcome {
	needed := func() (bool, error) { return !l.pending[opReboot], nil }
	call := func(ctx context.Context) (any, error) {
		_, err := l.cl.EC2.RebootInstances(ctx, &ec2.RebootInstancesInput{InstanceIds: l.ids})
		return map[string]int{"instances": len(l.ids)}, err
	}
	out := l.ensure(opReboot, "reboot of the instances", "ec2:RebootInstances", map[string]any{"instances": l.ids}, false, needed, call)
	l.rebootedAt = l.x.d.Clock.Now()
	return out
}

// wait polls until every instance is in the wanted state, or the timeout passes.
func (l *leg) wait(res Result) queue.Outcome {
	clock := l.x.d.Clock
	start := l.started
	// A reboot's status checks only count after the minimum wait, counted from
	// the reboot call: this attempt's, or an earlier attempt's when it made it.
	rebooted := l.rebootedAt
	if at := l.opTime(opReboot); !at.IsZero() && at.Before(rebooted) {
		rebooted = at
	}
	var failingSince time.Time
	failing := false
	for {
		if l.ctx.Err() != nil {
			return l.interrupted()
		}
		l.noteCancel()
		states, err := l.states()
		var ok map[string]bool
		if err == nil && l.plan.Do != "stop" {
			ok, err = l.checksOK()
		}
		switch {
		case err != nil && l.ctx.Err() != nil:
			return l.interrupted()
		case err != nil:
			if !failing {
				failing, failingSince = true, clock.Now()
				l.env.Log("warn", fmt.Sprintf("The instances could not be read (%s); trying again.", codeOf(err)))
			}
			if clock.Now().Sub(failingSince) >= readFailureLimit {
				l.env.Log("error", "The instances could not be read for "+readFailureLimit.String()+"; the outcome is not known.")
				return l.end("unknown", "could not read the instances for "+readFailureLimit.String(), resolve.ErrorDetail("ec2:DescribeInstances", err))
			}
		default:
			failing = false
			var waiting []string
			for _, id := range l.ids {
				state := states[id]
				if state == "terminated" || state == "shutting-down" {
					if l.plan.Do == "stop" {
						continue // gone is as stopped as it gets
					}
					short := fmt.Sprintf("%s was terminated", id)
					l.env.Log("error", short)
					return l.end("failed", short, "")
				}
				done := false
				switch l.plan.Do {
				case "stop":
					done = state == "stopped"
				case "start":
					done = state == "running" && ok[id]
				case "reboot":
					done = state == "running" && ok[id] && clock.Now().Sub(rebooted) >= rebootMinimumWait
				}
				if !done {
					waiting = append(waiting, id)
				}
			}
			if len(waiting) == 0 {
				l.env.Log("ok", fmt.Sprintf("%d instances: %s.", len(l.ids), map[string]string{"stop": "all stopped", "start": "all running with ok status checks", "reboot": "all rebooted and healthy"}[l.plan.Do]))
				return l.finish("succeeded", "", "", res)
			}
			if clock.Now().Sub(start) > l.timeout {
				short := fmt.Sprintf("%s still %s after %s", plural(len(waiting)), map[string]string{"stop": "stopping", "start": "starting", "reboot": "rebooting"}[l.plan.Do], l.timeout)
				l.env.Log("error", short+": "+strings.Join(waiting, ", "))
				return l.finish("failed", short, strings.Join(waiting, ", "), res)
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return l.interrupted()
		}
	}
}

func plural(n int) string {
	if n == 1 {
		return "1 instance was"
	}
	return fmt.Sprintf("%d instances were", n)
}

func (l *leg) finish(state, short, detail string, res Result) queue.Outcome {
	out := l.end(state, short, detail)
	out.Result, _ = json.Marshal(res)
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
func (l *leg) once(name, key string, intent any, repeatable bool, call func(ctx context.Context) (any, error)) attempt {
	var a attempt
	op, err := l.env.Do(l.ctx, name, key, intent, func() (any, error) {
		a.fnRan = true
		callCtx, cancel := l.callContext()
		defer cancel()
		result, err := call(callCtx)
		if err != nil {
			return nil, l.classify(&a, err, repeatable)
		}
		return result, nil
	})
	a.err, a.op = err, op
	if a.refuse && l.ctx.Err() != nil {
		a.refuse = false
	}
	return a
}

// classify marks a call's error as a refusal (HTTP 4xx: AWS looked at the
// request and said no) or wraps it as maybe applied.
func (l *leg) classify(a *attempt, err error, repeatable bool) error {
	if repeatable && isThrottle(err) {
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

// isThrottle reports whether err is AWS asking the caller to slow down. EC2
// answers that with HTTP 503 or 400 and the code RequestLimitExceeded, so on a
// call it is retried, never taken as a refusal. The codes are the AWS SDK's own
// list of throttle codes.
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

// ensure makes one change that is safe to repeat. needed reads the live state
// and says whether the change is still to be made: it is asked before the first
// attempt (the change may already be in place) and again when an earlier
// attempt left the change intended and unrecorded, in which case the change is
// repeated under a retry key only if the live state still lacks it.
func (l *leg) ensure(name, label, api string, intent any, repeatable bool, needed func() (bool, error), call func(ctx context.Context) (any, error)) *queue.Outcome {
	key := name + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	todo, err := needed()
	if err != nil {
		return l.readFailed(label, "ec2:DescribeInstances", err)
	}
	if !todo {
		delete(l.pending, name)
		l.env.Log("info", "The "+label+" is already in place.")
		return nil
	}
	a, inPlace, out := l.persist(name, key, intent, repeatable, needed, call, label, api)
	if out != nil {
		return out
	}
	if inPlace {
		// Found in place after a throttled try: one of its tries made the change.
		delete(l.pending, name)
		l.changed = true
		return nil
	}
	if errors.Is(a.err, runner.ErrAmbiguous) {
		todo, err = needed()
		if err != nil {
			return l.readFailed("interrupted "+label, "ec2:DescribeInstances", err)
		}
		delete(l.pending, name)
		if !todo {
			l.env.Log("ok", "An earlier attempt's "+label+" is in place.")
			return nil
		}
		a, inPlace, out = l.persist(name, fmt.Sprintf("%s:retry-%d", key, l.task.Leg.Attempt), intent, repeatable, needed, call, label, api)
		if out != nil {
			return out
		}
		if inPlace {
			l.changed = true
			return nil
		}
	}
	if out := l.refused(a, label, api); out != nil {
		return out
	}
	delete(l.pending, name)
	l.changed = l.changed || a.fnRan
	if a.fnRan {
		l.env.Log("info", "Done: "+label+".")
	} else {
		l.env.Log("info", "An earlier attempt did the "+label+".")
	}
	return nil
}

// maxEarlierTries bounds how many earlier failed keys a repeatable change walks past.
const maxEarlierTries = 50

// persist makes the call under key. A throttled call of a repeatable change is
// asked for again under a new key after a pause, once needed() has confirmed
// the change is still to be made. The leg's timeout counts from its start. When
// it has passed, needed() is read once more, because the SDK's own retries may
// have applied an earlier try. inPlace says the live state has the change.
func (l *leg) persist(name, key string, intent any, repeatable bool, needed func() (bool, error), call func(ctx context.Context) (any, error), label, api string) (a attempt, inPlace bool, out *queue.Outcome) {
	clock := l.x.d.Clock
	for try := 1; ; try++ {
		tryKey := key
		if try > 1 {
			tryKey = fmt.Sprintf("%s:throttle-%d", key, try)
		}
		a = l.once(name, tryKey, intent, repeatable, call)
		if repeatable && errors.Is(a.err, runner.ErrPreviouslyFailed) && throttledBefore(a.op) && try < maxEarlierTries {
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
			if !l.changed && len(l.ops) == 0 && l.env.CancelRequested(l.ctx) {
				l.env.Log("warn", "Cancelled before anything was changed.")
				return a, false, l.stopped("cancelled", "cancelled before the instances were changed", "")
			}
		}
		todo, err := needed()
		switch {
		case err != nil && expired:
			l.env.Log("error", fmt.Sprintf("%s was throttled for %s and the state could not be read.", api, l.timeout))
			return a, false, l.stopped("unknown", "could not confirm the "+label, resolve.ErrorDetail("ec2:DescribeInstances", err))
		case err != nil:
			return a, false, l.readFailed(label, "ec2:DescribeInstances", err)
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
	l.env.Log("error", fmt.Sprintf("The state needed for the %s could not be read (%s).", what, code))
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	return l.stopped(state, "could not read the instances' state: "+code, resolve.ErrorDetail(api, err))
}

// --- helpers ----------------------------------------------------------------------

// opTime is when the operation with this name was first recorded, or the zero
// time when there is none.
func (l *leg) opTime(name string) time.Time {
	for _, op := range l.ops {
		if op.Name == name {
			return op.At
		}
	}
	return time.Time{}
}

// noteCancel logs once that a cancel was asked for; it changes nothing.
func (l *leg) noteCancel() {
	if l.cancelLogged || !l.env.CancelRequested(l.ctx) {
		return
	}
	l.cancelLogged = true
	l.env.Log("warn", "a cancel was requested; finishing so the outcome is known")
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
	return l.end("unknown", "stopped while waiting for the instances", "")
}
