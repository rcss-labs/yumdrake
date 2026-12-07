// Package ssmcommand is the "ssm-command" step: run one shell command through
// Systems Manager (AWS-RunShellScript) on the EC2 instances the service's ec2
// tags selected at planning, and wait until every one ran it successfully.
//
// The command is sent at most once. The intent is recorded before the call
// (Env.Do), and whatever leaves a send in doubt (no answer, a runner that died
// between intent and result, a context that ended) is settled only by looking
// for the command by its exact Comment: found means adopted, not found means
// the leg ends unknown. No path sends again on "not found". The SDK's own
// retries are turned off for the send, so a lost reply cannot start the command
// twice behind the executor's back.
//
// Only the pinned instance ids are sent to, never tag targets, and only after a
// fresh listing by the tags shows the same set and every instance is online.
//
// What the instances print is shown in the run log cut (last 50 lines per
// stream, 1000 bytes per line, control characters removed) and masked with the
// run's secret values; the masker is read before anything is sent. Log lines
// and outcomes name AWS failures by error code and request id; AWS error
// messages are not copied.
//
// IAM actions called: ec2:DescribeInstances, ssm:DescribeInstanceInformation,
// ssm:SendCommand, ssm:ListCommands, ssm:ListCommandInvocations,
// ssm:GetCommandInvocation and ssm:CancelCommand.
package ssmcommand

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
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Operation names. Neither is "update-service" or "put-config".
const (
	opSend   = "send-command"
	opCancel = "cancel-command"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	documentName  = "AWS-RunShellScript"
	// readFailureLimit is how long reads may fail in a row before the outcome is unknown.
	readFailureLimit = 2 * time.Minute
	// throttleLimit is how long a throttled send is asked again before the leg fails.
	throttleLimit = 2 * time.Minute
	// searchWait is the pause between the two searches for an unconfirmed send.
	searchWait = 30 * time.Second
	// searchLookback is how far before the intent the search starts.
	searchLookback = 5 * time.Minute
	// maxSearchPages bounds the pages of ListCommands one search reads.
	maxSearchPages = 10
	// cancelWait is how long every invocation has to reach a final status after a cancel.
	cancelWait = time.Minute
	// maxEarlierTries bounds how many earlier throttled keys a send walks past.
	maxEarlierTries = 50
	// sendTimeoutSeconds is how long SSM tries to deliver the command to an instance.
	sendTimeoutSeconds = 60
)

// throttleMarker starts the text of an operation recorded as failed because
// AWS throttled the call, so a later attempt can tell it from a refusal.
const throttleMarker = "yumdrake-throttled: "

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
	Clients    func(cfg aws.Config) Clients
	Options    awsx.Options
	PollEvery  time.Duration // default 5s
	OnlineWait time.Duration // default 2m
	// Masker returns, for the manifest of the run, the function that masks the
	// run's secret values in a text (nil when the run has no secrets, and then
	// nothing was read). nil Masker means no masking. An error means the
	// secrets could not be read: nothing is sent then.
	Masker func(ctx context.Context, manifestJSON []byte) (func(string) string, error)
	Clock  Clock // nil means real time
}

// Result is the leg's result: what the web shows for the step.
type Result struct {
	CommandID  string           `json:"command_id"`
	Instances  []InstanceResult `json:"instances"`
	NotStarted int              `json:"not_started,omitempty"`
}

// InstanceResult is one instance's part of the result.
type InstanceResult struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Status is the invocation's status in Systems Manager, or "NotStarted".
	Status string `json:"status"`
	// ExitCode is absent when the instance did not run the command.
	ExitCode *int32 `json:"exit_code,omitempty"`
}

const statusNotStarted = "NotStarted"

type executor struct{ d Deps }

// New returns the "ssm-command" executor.
func New(d Deps) runner.Executor {
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config) Clients { return NewClients(cfg, options) }
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	if d.OnlineWait <= 0 {
		d.OnlineWait = 2 * time.Minute
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	return &executor{d: d}
}

// leg is one execution of the step for one service.
type leg struct {
	x           *executor
	ctx         context.Context
	env         runner.Env
	task        queue.Claimed
	plan        manifest.StepPlan
	cl          Clients
	ops         []store.Op
	ids         []string          // the pinned instance ids, sorted
	names       map[string]string // instance names from the plan
	timeout     time.Duration
	concurrency int
	started     time.Time
	// mask hides the run's secrets in output; maskErr says they could not be read.
	mask    func(string) string
	maskErr error

	commandID string
	sentAt    time.Time
	// last is the latest snapshot read of the command.
	last         *snapshot
	cancelled    bool // CancelCommand was asked for, by this or an earlier attempt
	cancelLogged bool
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, started: x.d.Clock.Now(), names: map[string]string{}}
	if !l.readPlan() || l.plan.Unreadable || l.plan.Region == "" || len(l.plan.Instances) == 0 || l.plan.Shell == "" {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	for _, instance := range l.plan.Instances {
		l.ids = append(l.ids, instance.ID)
		l.names[instance.ID] = instance.Name
	}
	sort.Strings(l.ids)
	l.timeout = l.plan.CommandTimeout
	if l.timeout <= 0 {
		l.timeout = spec.SSMDefaultTimeout
	}
	l.concurrency = l.plan.MaxConcurrency
	if l.concurrency < 1 {
		l.concurrency = spec.SSMDefaultConcurrency
	}

	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	l.ops = ops
	earlier, out := l.earlierSends()
	if out != nil {
		return *out
	}

	fresh := l.commandID == "" && len(earlier.intended) == 0
	if fresh && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was sent.")
		return l.end("cancelled", "cancelled before the command was sent", "")
	}
	// What the command prints may hold a secret of the run: read them before
	// anything is sent, so a send never happens that could not be shown masked.
	if x.d.Masker != nil {
		l.mask, l.maskErr = x.d.Masker(ctx, task.Run.Manifest)
		if l.maskErr != nil && fresh {
			env.Log("error", "The run's secrets could not be read to mask the output; nothing was sent.")
			return l.end("failed", "the run's secrets could not be read; nothing was sent", resolve.ErrorDetail("reading the run's secrets", l.maskErr))
		}
	}
	if fresh {
		if size := len(spec.SSMScript(l.plan.Shell, l.plan.Env)); size > spec.SSMScriptMaxBytes {
			short := fmt.Sprintf("the command with its env is %d bytes once filled in, at most %d are allowed", size, spec.SSMScriptMaxBytes)
			env.Log("error", short+"; nothing was sent.")
			return l.end("failed", short, "")
		}
	}

	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, l.plan.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)

	switch {
	case l.commandID != "":
		l.env.Log("info", "Command "+l.commandID+" was sent by an earlier attempt; waiting for it, not sending again.")
	case len(earlier.intended) > 0:
		if out := l.adopt(earlier.intended); out != nil {
			return *out
		}
	default:
		if out := l.preflight(); out != nil {
			return *out
		}
		if out := l.send(); out != nil {
			return *out
		}
	}
	return l.wait()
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

// --- earlier attempts -------------------------------------------------------------------

// earlierOps is what earlier attempts left of the send.
type earlierOps struct {
	intended []store.Op // sent, or maybe sent, with no result recorded
}

// earlierSends reads the leg's operations: a recorded command id (set on l), the
// sends left in doubt, a refusal.
func (l *leg) earlierSends() (earlierOps, *queue.Outcome) {
	var earlier earlierOps
	refused := false
	for _, op := range l.ops {
		if op.Name == opCancel {
			l.cancelled = true
		}
		if op.Name != opSend {
			continue
		}
		switch op.State {
		case "done":
			var recorded struct {
				CommandID string `json:"command_id"`
			}
			if l.commandID != "" {
				continue
			}
			if json.Unmarshal(op.Result, &recorded) != nil || recorded.CommandID == "" {
				l.env.Log("error", "The command id an earlier attempt recorded could not be read.")
				out := l.end("unknown", "could not read the recorded command id", "")
				return earlier, &out
			}
			l.commandID, l.sentAt = recorded.CommandID, l.opTime(op)
		case "intended":
			earlier.intended = append(earlier.intended, op)
		case "failed":
			if !throttledBefore(op) {
				refused = true
			}
		}
	}
	if l.commandID == "" && len(earlier.intended) == 0 && refused {
		l.env.Log("error", "An earlier attempt's send was refused and is not repeated.")
		out := l.end("failed", "an earlier attempt's send was refused", "")
		return earlier, &out
	}
	return earlier, nil
}

// opTime is when the operation was recorded; the start of this attempt when the
// record has no time.
func (l *leg) opTime(op store.Op) time.Time {
	if op.At.IsZero() {
		return l.started
	}
	return op.At
}

// throttledBefore says whether an operation was recorded failed by a throttle.
func throttledBefore(op store.Op) bool {
	var recorded struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(op.Result, &recorded) == nil && strings.HasPrefix(recorded.Error, throttleMarker)
}

// --- before the send ----------------------------------------------------------------------

// preflight makes the checks a send needs: the instances the tags select now are
// the pinned ones, and every one is online.
func (l *leg) preflight() *queue.Outcome {
	live, err := l.find()
	if err != nil {
		return l.readFailed("listing of the instances", "ec2:DescribeInstances", err)
	}
	if got := idsOf(live); !slices.Equal(got, l.ids) {
		short := fmt.Sprintf("the instances changed since planning: %d found, %d planned", len(got), len(l.ids))
		l.env.Log("error", short+"; nothing was sent.")
		return l.stop("failed", short, "nothing was sent")
	}
	return l.waitOnline()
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
	err = resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) error {
		found, err = resolve.FindInstances(ctx, l.cl.EC2, spec.TagSelector{Region: l.plan.Region, Tags: l.plan.Tags})
		return err
	})
	return found, err
}

// pings reads how Systems Manager sees each pinned instance; an instance it does
// not list is absent.
func (l *leg) pings() (map[string]string, error) {
	pings := make(map[string]string, len(l.ids))
	var token *string
	for {
		callCtx, cancel := l.callContext()
		page, err := l.cl.SSM.DescribeInstanceInformation(callCtx, &ssm.DescribeInstanceInformationInput{
			Filters:    []ssmtypes.InstanceInformationStringFilter{{Key: aws.String("InstanceIds"), Values: l.ids}},
			MaxResults: aws.Int32(50), NextToken: token,
		})
		cancel()
		if err != nil {
			return nil, err
		}
		for _, info := range page.InstanceInformationList {
			pings[aws.ToString(info.InstanceId)] = string(info.PingStatus)
		}
		if page.NextToken == nil || aws.ToString(page.NextToken) == "" {
			return pings, nil
		}
		token = page.NextToken
	}
}

// waitOnline waits up to Deps.OnlineWait until every pinned instance is online.
func (l *leg) waitOnline() *queue.Outcome {
	clock := l.x.d.Clock
	deadline := clock.Now().Add(l.x.d.OnlineWait)
	for {
		var pings map[string]string
		err := resolve.Retry(l.ctx, 4, time.Second, func(context.Context) (err error) {
			pings, err = l.pings()
			return err
		})
		if err != nil {
			return l.readFailed("Systems Manager's view of the instances", "ssm:DescribeInstanceInformation", err)
		}
		var notOnline []string
		for _, id := range l.ids {
			if pings[id] != "Online" {
				status := pings[id]
				if status == "" {
					status = "not listed"
				}
				notOnline = append(notOnline, id+"|"+status)
			}
		}
		if len(notOnline) == 0 {
			return nil
		}
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancelled before anything was sent.")
			return l.stop("cancelled", "cancelled before the command was sent", "")
		}
		if !clock.Now().Before(deadline) {
			short := unreachable(notOnline)
			l.env.Log("error", short+".")
			return l.stop("failed", short, "")
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			l.env.Log("warn", "Stopped while waiting for the instances; nothing was sent.")
			return l.stop("unknown", "stopped while waiting for the instances; nothing was sent", "")
		}
	}
}

// unreachable words the failure for entries "id|status".
func unreachable(notOnline []string) string {
	if len(notOnline) == 1 {
		id, status, _ := strings.Cut(notOnline[0], "|")
		return fmt.Sprintf("%s is not reachable through Systems Manager (%s); nothing was sent", id, status)
	}
	parts := make([]string, len(notOnline))
	for i, entry := range notOnline {
		id, status, _ := strings.Cut(entry, "|")
		parts[i] = id + ": " + status
	}
	return fmt.Sprintf("%d instances are not reachable through Systems Manager (%s); nothing was sent", len(notOnline), strings.Join(parts, ", "))
}

// --- the send ---------------------------------------------------------------------------

// comment names a send for the search that settles it: run, leg and operation key.
func (l *leg) comment(key string) string {
	return fmt.Sprintf("yumdrake run %d leg %d %s", l.task.Run.ID, l.task.Leg.ID, key)
}

// attempt is one call of Env.Do.
type attempt struct {
	err       error // from Do
	fnRan     bool
	fnErr     error // what fn returned, nil on success
	refuse    bool  // fnErr is a definite refusal
	throttled bool  // AWS turned the call away before acting on it
	op        store.Op
}

// once makes one change through Env.Do under the per-call timeout.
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

// classify marks a call's error as a throttle (safe to ask again), a refusal
// (HTTP 4xx: AWS looked at the request and said no) or maybe applied.
func (l *leg) classify(a *attempt, err error, repeatable bool) error {
	if repeatable && isThrottle(err) {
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

// isThrottle reports whether err is AWS asking the caller to slow down: the
// call was rejected before anything happened.
func isThrottle(err error) bool {
	_, throttled := retry.DefaultThrottleErrorCodes[resolve.ErrorCode(err)]
	return throttled
}

// send makes the one SendCommand. A throttled send was rejected before acting
// and is repeated under a new key; anything in doubt is settled by the search.
func (l *leg) send() *queue.Outcome {
	clock := l.x.d.Clock
	baseKey := opSend + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	script := spec.SSMScript(l.plan.Shell, l.plan.Env)
	throttledSince := time.Time{}
	if l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before anything was sent.")
		return l.stop("cancelled", "cancelled before the command was sent", "")
	}
	l.env.Log("info", fmt.Sprintf("Sending the command to %d instances (%s), %d at a time, timeout %s each.", len(l.ids), strings.Join(l.ids, ", "), l.concurrency, l.timeout))
	for try := 1; ; try++ {
		key := baseKey
		if try > 1 {
			key = fmt.Sprintf("%s:throttle-%d", baseKey, try)
		}
		comment := l.comment(key)
		intentAt := clock.Now()
		a := l.once(opSend, key, map[string]any{"instances": l.ids, "comment": comment}, true, func(ctx context.Context) (any, error) {
			out, err := l.cl.SSM.SendCommand(ctx, &ssm.SendCommandInput{
				DocumentName:   aws.String(documentName),
				InstanceIds:    l.ids,
				Parameters:     map[string][]string{"commands": {script}, "executionTimeout": {strconv.Itoa(int(l.timeout / time.Second))}},
				TimeoutSeconds: aws.Int32(sendTimeoutSeconds),
				MaxConcurrency: aws.String(strconv.Itoa(l.concurrency)),
				MaxErrors:      aws.String("0"),
				Comment:        aws.String(comment),
			}, func(o *ssm.Options) { o.RetryMaxAttempts = 1 }) // a lost reply is settled by the search, never by an SDK retry
			if err != nil {
				return nil, err
			}
			if out.Command == nil || aws.ToString(out.Command.CommandId) == "" {
				return nil, fmt.Errorf("%w: the answer names no command", runner.ErrMaybeApplied)
			}
			return map[string]string{"command_id": aws.ToString(out.Command.CommandId)}, nil
		})
		switch {
		case a.err == nil:
			var recorded struct {
				CommandID string `json:"command_id"`
			}
			if json.Unmarshal(a.op.Result, &recorded) != nil || recorded.CommandID == "" {
				l.env.Log("error", "The command id could not be read from the record of the send.")
				return l.stop("unknown", "could not read the recorded command id", "")
			}
			l.commandID = recorded.CommandID
			l.sentAt = clock.Now()
			if !a.fnRan {
				l.sentAt = l.opTime(a.op)
			}
			l.env.Log("ok", "Command "+l.commandID+" sent.")
			return nil
		case errors.Is(a.err, runner.ErrPreviouslyFailed) && throttledBefore(a.op) && try < maxEarlierTries:
			continue // an earlier attempt's try was throttled: ask under the next key
		case errors.Is(a.err, runner.ErrPreviouslyFailed):
			l.env.Log("error", "An earlier attempt's send was refused and is not repeated.")
			return l.stop("failed", "an earlier attempt's send was refused", "")
		case a.throttled:
			if throttledSince.IsZero() {
				throttledSince = intentAt
			}
			if clock.Now().Sub(throttledSince) > throttleLimit {
				l.env.Log("error", fmt.Sprintf("ssm:SendCommand was throttled for %s; nothing was sent.", throttleLimit))
				return l.stop("failed", fmt.Sprintf("%s was throttled for %s, so the command was not sent", codeOf(a.fnErr), throttleLimit), resolve.ErrorDetail("ssm:SendCommand", a.fnErr))
			}
			l.env.Log("warn", "ssm:SendCommand was throttled; trying again.")
			if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
				return l.stop("unknown", "stopped while waiting to repeat the send", "")
			}
			if l.env.CancelRequested(l.ctx) {
				l.env.Log("warn", "Cancelled before anything was sent.")
				return l.stop("cancelled", "cancelled before the command was sent", "")
			}
			continue
		case a.refuse:
			code := codeOf(a.fnErr)
			l.env.Log("error", fmt.Sprintf("ssm:SendCommand was refused (%s); nothing ran.", code))
			return l.stop("failed", code+" on ssm:SendCommand", resolve.ErrorDetail("ssm:SendCommand", a.fnErr))
		case !a.fnRan && !errors.Is(a.err, runner.ErrAmbiguous):
			l.env.Log("error", "The send could not be recorded; nothing was sent.")
			return l.stop("unknown", "could not record the send", resolve.ErrorDetail("recording the send", a.err))
		default:
			// No answer, or a send left intended: it may have been made.
			l.env.Log("warn", "It is not known whether the command was sent; looking for it.")
			at := a.op.At
			if at.IsZero() {
				at = intentAt
			}
			return l.adopt([]store.Op{{Name: opSend, Key: key, At: at}})
		}
	}
}

// adopt settles sends left in doubt by looking for the command by its exact
// comment. Found: its id is adopted. Not found: once more after a pause, then
// the leg ends unknown; nothing is sent either way.
func (l *leg) adopt(intended []store.Op) *queue.Outcome {
	comments := make(map[string]bool, len(intended))
	since := l.opTime(intended[0])
	for _, op := range intended {
		comments[l.comment(op.Key)] = true
		if at := l.opTime(op); at.Before(since) {
			since = at
		}
	}
	since = since.Add(-searchLookback)
	for search := 1; search <= 2; search++ {
		found, err := l.search(comments, since)
		switch {
		case err != nil:
			l.env.Log("error", fmt.Sprintf("The commands could not be searched (%s); it is not known whether the command was sent.", codeOf(err)))
			return l.stop("unknown", "could not confirm that the command was sent", resolve.ErrorDetail("ssm:ListCommands", err))
		case found != nil:
			l.commandID = aws.ToString(found.CommandId)
			l.sentAt = l.opTime(intended[0])
			if found.RequestedDateTime != nil {
				l.sentAt = *found.RequestedDateTime
			}
			l.env.Log("ok", "Found command "+l.commandID+" by its comment; waiting for it, not sending again.")
			return nil
		case search == 1:
			l.env.Log("info", "The command was not found yet; looking once more in "+searchWait.String()+".")
			if err := l.x.d.Clock.Sleep(l.ctx, searchWait); err != nil {
				return l.stop("unknown", "could not confirm that the command was sent", "")
			}
		}
	}
	l.env.Log("error", "No command with this leg's comment was found; it is not known whether it was sent. Nothing is sent again.")
	return l.stop("unknown", "could not confirm that the command was sent", "")
}

// search looks through the recent AWS-RunShellScript commands for one whose
// comment is exactly one of comments.
func (l *leg) search(comments map[string]bool, since time.Time) (*ssmtypes.Command, error) {
	var token *string
	for page := 0; page < maxSearchPages; page++ {
		var out *ssm.ListCommandsOutput
		err := resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) (err error) {
			out, err = l.cl.SSM.ListCommands(ctx, &ssm.ListCommandsInput{
				Filters: []ssmtypes.CommandFilter{
					{Key: ssmtypes.CommandFilterKeyDocumentName, Value: aws.String(documentName)},
					{Key: ssmtypes.CommandFilterKeyInvokedAfter, Value: aws.String(since.UTC().Format(time.RFC3339))},
				},
				MaxResults: aws.Int32(50), NextToken: token,
			})
			return err
		})
		if err != nil {
			return nil, err
		}
		for i := range out.Commands {
			if comments[aws.ToString(out.Commands[i].Comment)] {
				return &out.Commands[i], nil
			}
		}
		if out.NextToken == nil || aws.ToString(out.NextToken) == "" {
			return nil, nil
		}
		token = out.NextToken
	}
	return nil, nil
}

// --- waiting ----------------------------------------------------------------------------

// snapshot is one read of the command and its invocations.
type snapshot struct {
	status      ssmtypes.CommandStatus
	invocations map[string]ssmtypes.CommandInvocation
}

func (s *snapshot) commandFinal() bool {
	switch s.status {
	case ssmtypes.CommandStatusSuccess, ssmtypes.CommandStatusFailed, ssmtypes.CommandStatusTimedOut, ssmtypes.CommandStatusCancelled:
		return true
	}
	return false
}

// running lists the pinned ids whose invocation may still be doing something:
// started and not final, or not started while the command can still start it.
func (s *snapshot) running(ids []string) []string {
	var running []string
	for _, id := range ids {
		inv, listed := s.invocations[id]
		switch {
		case !listed:
			if !s.commandFinal() {
				running = append(running, id)
			}
		case inv.Status == ssmtypes.CommandInvocationStatusInProgress || inv.Status == ssmtypes.CommandInvocationStatusCancelling:
			running = append(running, id)
		case !s.commandFinal() && (inv.Status == ssmtypes.CommandInvocationStatusPending || inv.Status == ssmtypes.CommandInvocationStatusDelayed):
			running = append(running, id)
		}
	}
	return running
}

// done says the command is final and no instance is still running it.
func (s *snapshot) done() bool {
	if !s.commandFinal() {
		return false
	}
	for _, inv := range s.invocations {
		if inv.Status == ssmtypes.CommandInvocationStatusInProgress || inv.Status == ssmtypes.CommandInvocationStatusCancelling {
			return false
		}
	}
	return true
}

// succeeded says every pinned instance ran the command to success.
func (s *snapshot) succeeded(ids []string) bool {
	if s.status != ssmtypes.CommandStatusSuccess {
		return false
	}
	for _, id := range ids {
		if inv, ok := s.invocations[id]; !ok || inv.Status != ssmtypes.CommandInvocationStatusSuccess {
			return false
		}
	}
	return true
}

// read asks for the command and its invocations.
func (l *leg) read() (*snapshot, error) {
	callCtx, cancel := l.callContext()
	list, err := l.cl.SSM.ListCommands(callCtx, &ssm.ListCommandsInput{CommandId: aws.String(l.commandID)})
	cancel()
	if err != nil {
		return nil, err
	}
	if len(list.Commands) == 0 {
		return nil, errCommandNotListed
	}
	snap := &snapshot{status: list.Commands[0].Status, invocations: map[string]ssmtypes.CommandInvocation{}}
	var token *string
	for {
		callCtx, cancel := l.callContext()
		page, err := l.cl.SSM.ListCommandInvocations(callCtx, &ssm.ListCommandInvocationsInput{CommandId: aws.String(l.commandID), NextToken: token})
		cancel()
		if err != nil {
			return nil, err
		}
		for _, inv := range page.CommandInvocations {
			snap.invocations[aws.ToString(inv.InstanceId)] = inv
		}
		if page.NextToken == nil || aws.ToString(page.NextToken) == "" {
			break
		}
		token = page.NextToken
	}
	l.last = snap
	return snap, nil
}

// errCommandNotListed is a read that did not find the command; its code names it.
var errCommandNotListed = errors.New("the command is not in the list yet")

// wait polls until the command is final, the longest time has passed, or a
// cancel is asked for.
func (l *leg) wait() queue.Outcome {
	clock := l.x.d.Clock
	longest := spec.SSMLongestTime(len(l.ids), l.concurrency, l.timeout)
	deadline := l.sentAt.Add(longest)
	var failingSince time.Time
	failing := false
	for {
		if l.ctx.Err() != nil {
			return l.interrupted()
		}
		snap, err := l.read()
		switch {
		case err != nil && l.ctx.Err() != nil:
			return l.interrupted()
		case err != nil:
			if !failing {
				failing, failingSince = true, clock.Now()
				l.env.Log("warn", fmt.Sprintf("The command could not be read (%s); trying again.", codeOf(err)))
			}
			if clock.Now().Sub(failingSince) >= readFailureLimit {
				l.env.Log("error", "The command could not be read for "+readFailureLimit.String()+"; the outcome is not known.")
				return l.finish("unknown", "could not read the command for "+readFailureLimit.String(), resolve.ErrorDetail("ssm:ListCommands", err), nil)
			}
		default:
			failing = false
			switch {
			case snap.done():
				return l.conclude(snap, l.earlierStop(deadline), longest)
			case l.env.CancelRequested(l.ctx) || (l.cancelled && !clock.Now().After(deadline)):
				// A cancel op left before the time is up is a cancel, even when the
				// flag cannot be read now.
				l.noteCancel()
				return l.stopCommand(snap, "cancel", longest)
			case clock.Now().After(deadline):
				return l.stopCommand(snap, "timeout", longest)
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return l.interrupted()
		}
	}
}

// earlierStop says why the command was stopped when an earlier attempt already
// cancelled it: "cancel" while a cancel is asked for or the longest time is not up,
// else "timeout". "" for a command nobody cancelled.
func (l *leg) earlierStop(deadline time.Time) string {
	switch {
	case !l.cancelled:
		return ""
	case l.env.CancelRequested(l.ctx) || !l.x.d.Clock.Now().After(deadline):
		return "cancel"
	}
	return "timeout"
}

// noteCancel logs once that a cancel was asked for.
func (l *leg) noteCancel() {
	if l.cancelLogged {
		return
	}
	l.cancelLogged = true
	l.env.Log("warn", "A cancel was requested; stopping the command.")
}

// stopCommand cancels the command, once, and waits up to a minute for every
// invocation to reach a final status. reason is "cancel" or "timeout".
func (l *leg) stopCommand(snap *snapshot, reason string, longest time.Duration) queue.Outcome {
	clock := l.x.d.Clock
	unfinished := len(snap.running(l.ids))
	if !l.cancelled {
		l.cancelled = true
		key := opCancel + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
		a := l.once(opCancel, key, map[string]any{"command_id": l.commandID}, false, func(ctx context.Context) (any, error) {
			_, err := l.cl.SSM.CancelCommand(ctx, &ssm.CancelCommandInput{CommandId: aws.String(l.commandID)})
			return map[string]string{"command_id": l.commandID}, err
		})
		if a.err != nil {
			l.env.Log("warn", fmt.Sprintf("ssm:CancelCommand did not go through (%s); it is not asked for again.", codeOf(firstErr(a.fnErr, a.err))))
		} else {
			l.env.Log("info", "Asked Systems Manager to cancel the command.")
		}
	}
	waitUntil := clock.Now().Add(cancelWait)
	for {
		if l.ctx.Err() != nil {
			return l.interrupted()
		}
		if latest, err := l.read(); err == nil {
			if latest.done() {
				return l.conclude(latest, reason, longest, unfinished)
			}
		}
		if !clock.Now().Before(waitUntil) {
			break
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return l.interrupted()
		}
	}
	running := l.ids
	if l.last != nil {
		if r := l.last.running(l.ids); len(r) > 0 {
			running = r
		}
	}
	short := "the command may still be running on " + strings.Join(running, ", ")
	l.env.Log("error", short+".")
	return l.finish("unknown", short, "command "+l.commandID+" in Systems Manager", nil)
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (l *leg) interrupted() queue.Outcome {
	l.env.Log("warn", "Stopped while waiting; the outcome is not known.")
	return l.finish("unknown", "stopped while waiting for the command", "command "+l.commandID+" in Systems Manager", nil)
}

func codeOf(err error) string {
	if code := resolve.ErrorCode(err); code != "" {
		return code
	}
	return "RequestFailed"
}

// --- the end ----------------------------------------------------------------------------

// conclude ends the leg once the command is final and no instance runs it.
// reason is "" for a command that ended by itself, "cancel" or "timeout" when
// the leg stopped it; unfinished is how many instances had not finished then.
func (l *leg) conclude(snap *snapshot, reason string, longest time.Duration, unfinished ...int) queue.Outcome {
	details := l.fetch(snap)
	entries := l.entries(snap, details)
	l.logOutputs(entries, details)
	if snap.succeeded(l.ids) {
		l.env.Log("ok", fmt.Sprintf("The command succeeded on %d instances.", len(l.ids)))
		out := l.finish("succeeded", "", "", entries)
		out.Outputs = map[string]string{"command_id": l.commandID, "instances": strconv.Itoa(len(l.ids))}
		return out
	}
	detail := "command " + l.commandID + " in Systems Manager"
	switch reason {
	case "cancel":
		l.env.Log("warn", "The command was cancelled and no instance runs it any more.")
		return l.finish("cancelled", "cancelled; the command no longer runs on any instance", detail, entries)
	case "timeout":
		n := 0
		if len(unfinished) > 0 {
			n = unfinished[0]
		} else {
			// A takeover: the count is what the cancel left unfinished.
			for _, entry := range entries {
				if entry.Status != string(ssmtypes.CommandInvocationStatusSuccess) && entry.Status != string(ssmtypes.CommandInvocationStatusFailed) {
					n++
				}
			}
		}
		short := "the command had not finished after " + shortDuration(longest)
		if n > 0 {
			short = fmt.Sprintf("%s had not finished after %s", instances(n), shortDuration(longest))
		}
		l.env.Log("error", short+"; it was cancelled.")
		return l.finish("failed", short, detail, entries)
	}
	short := failureText(entries, len(l.ids), snap.status)
	l.env.Log("error", short+".")
	return l.finish("failed", short, detail, entries)
}

// shortDuration writes a duration the way the plan reads it: 22m, 1h30m.
func shortDuration(d time.Duration) string {
	text := d.String()
	if strings.HasSuffix(text, "m0s") {
		text = strings.TrimSuffix(text, "0s")
	}
	if strings.HasSuffix(text, "h0m") {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}

// instances words a count: "1 instance", "3 instances".
func instances(n int) string {
	if n == 1 {
		return "1 instance"
	}
	return fmt.Sprintf("%d instances", n)
}

// failureText is "the command failed on 1 of 3 instances (i-0abc: exit 3); 1
// instance was not started".
func failureText(entries []InstanceResult, total int, status ssmtypes.CommandStatus) string {
	var failed []string
	notStarted := 0
	for _, entry := range entries {
		switch {
		case entry.Status == statusNotStarted:
			notStarted++
		case entry.Status != string(ssmtypes.CommandInvocationStatusSuccess):
			what := entry.Status
			if entry.ExitCode != nil && *entry.ExitCode != 0 {
				what = fmt.Sprintf("exit %d", *entry.ExitCode)
			}
			failed = append(failed, entry.ID+": "+what)
		}
	}
	shown := failed
	if len(shown) > 5 {
		shown = append(append([]string{}, failed[:5]...), fmt.Sprintf("and %d more", len(failed)-5))
	}
	short := fmt.Sprintf("the command ended as %s", status)
	if len(failed) > 0 {
		short = fmt.Sprintf("the command failed on %d of %d instances (%s)", len(failed), total, strings.Join(shown, ", "))
	}
	if notStarted > 0 {
		verb := "were"
		if notStarted == 1 {
			verb = "was"
		}
		short += "; " + instances(notStarted) + " " + verb + " not started"
	}
	return short
}

// finish builds the outcome with the leg result. entries nil means the result is
// made from the last snapshot read.
func (l *leg) finish(state, short, detail string, entries []InstanceResult) queue.Outcome {
	if entries == nil {
		entries = l.entries(l.last, nil)
	}
	res := Result{CommandID: l.commandID, Instances: entries}
	for _, entry := range entries {
		if entry.Status == statusNotStarted {
			res.NotStarted++
		}
	}
	out := queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
	out.Result, _ = json.Marshal(res)
	return out
}

// entries makes the per-instance results from a snapshot (nil: nothing read).
func (l *leg) entries(snap *snapshot, details map[string]detail) []InstanceResult {
	entries := make([]InstanceResult, 0, len(l.ids))
	for _, id := range l.ids {
		entry := InstanceResult{ID: id, Name: l.names[id], Status: "Unknown"}
		if snap != nil {
			entry.Status = statusNotStarted
			if inv, listed := snap.invocations[id]; listed {
				if name := aws.ToString(inv.InstanceName); name != "" && entry.Name == "" {
					entry.Name = name
				}
				entry.Status = string(inv.Status)
				pending := inv.Status == ssmtypes.CommandInvocationStatusPending || inv.Status == ssmtypes.CommandInvocationStatusDelayed
				if pending && snap.commandFinal() {
					entry.Status = statusNotStarted
				}
			}
		}
		if d, ok := details[id]; ok && d.read && d.exit >= 0 {
			exit := d.exit
			entry.ExitCode = &exit
		}
		entries = append(entries, entry)
	}
	return entries
}

// stop ends the leg before anything was sent, or while a send is in doubt.
func (l *leg) stop(state, short, detail string) *queue.Outcome {
	out := l.end(state, short, detail)
	return &out
}

func (l *leg) end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// readFailed ends the leg after a read that decided whether to send failed;
// nothing was sent.
func (l *leg) readFailed(what, api string, err error) *queue.Outcome {
	code := codeOf(err)
	l.env.Log("error", fmt.Sprintf("The %s could not be read (%s); nothing was sent.", what, code))
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	return l.stop(state, "could not read the "+what+": "+code+"; nothing was sent", resolve.ErrorDetail(api, err))
}
