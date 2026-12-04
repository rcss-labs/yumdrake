// Package logcheck is the "log-check" executor: it watches a service's
// CloudWatch log for a while and fails when a filter pattern matches too many
// lines. After a deploy a health URL can be green while the log fills with
// errors.
//
// The leg counts the events that match the pattern from the moment it starts
// until the step's watch has passed, reading every poll interval (15 seconds).
// It fails as soon as the count is above max and succeeds when the watch passes
// with the count within max. The step only reads: it takes no lock and changes
// nothing in the account.
//
// The log groups are the ones the plan pinned from the service's logs block;
// for a service without it they are the awslogs groups of the service's current
// task definition, read when the leg starts so that a deploy earlier in the
// run is seen. With no log group at all the leg fails: it never reports success
// without having read.
//
// Events are counted once. Every read asks for the window from a little before
// the previous read began (readOverlap, room for the delay between an event's
// timestamp and CloudWatch showing it) to the end of the watch, and an event
// already counted is recognised by its id, so overlapping windows and paging do
// not count it twice and a late event is not missed. The last read begins only
// after the watch has ended and a short settle, so events stamped inside the
// watch but shown just after it are counted.
//
// What a takeover needs is checkpointed: the leg's start (the watch is counted
// from it, whatever runner reads), the log groups, when the last read began,
// the count, how many lines were shown and the ids of the events still inside
// the overlap. No text of the log is kept; the first matching lines (at most
// maxShown, each cut to maxLineChars) are written to the leg log only.
//
// A read that is not answered or is throttled is repeated until reads have
// failed for readFailureLimit in a row; then the leg fails with the error code.
// An error that waiting cannot cure (an invalid pattern, access denied, a log
// group that does not exist) fails the leg at once.
//
// IAM actions called: logs:FilterLogEvents on the log groups, and, for a
// service without a logs block, ecs:DescribeServices and
// ecs:DescribeTaskDefinition. AWS error messages are not copied: the log and
// the outcome name an error by its code and request id.
package logcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// ECSAPI is the part of the ECS client the step uses to find the log groups of
// the service's task definition. *ecs.Client satisfies it.
type ECSAPI interface {
	DescribeServices(ctx context.Context, in *ecs.DescribeServicesInput, opts ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error)
	DescribeTaskDefinition(ctx context.Context, in *ecs.DescribeTaskDefinitionInput, opts ...func(*ecs.Options)) (*ecs.DescribeTaskDefinitionOutput, error)
}

// LogsAPI is the part of the CloudWatch Logs client the step uses.
// *cloudwatchlogs.Client satisfies it.
type LogsAPI interface {
	FilterLogEvents(ctx context.Context, in *cloudwatchlogs.FilterLogEventsInput, opts ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error)
}

// Clients are the AWS clients for one account and region.
type Clients struct {
	ECS  ECSAPI
	Logs LogsAPI
}

// NewClients builds the SDK clients over cfg. When o names an endpoint (a
// local emulator) every client is pointed at it.
func NewClients(cfg aws.Config, o awsx.Options) Clients {
	var endpoint *string
	if o.EndpointURL != "" {
		endpoint = aws.String(o.EndpointURL)
	}
	return Clients{
		ECS: ecs.NewFromConfig(cfg, func(opts *ecs.Options) {
			if endpoint != nil {
				opts.BaseEndpoint = endpoint
			}
		}),
		Logs: cloudwatchlogs.NewFromConfig(cfg, func(opts *cloudwatchlogs.Options) {
			if endpoint != nil {
				opts.BaseEndpoint = endpoint
			}
		}),
	}
}

// Clock lets tests run the wait without real time.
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
	// account in a region. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// Clients builds the AWS clients for a region; nil means NewClients(cfg, Options).
	Clients   func(cfg aws.Config, region string) Clients
	Options   awsx.Options
	PollEvery time.Duration // default 15s
	Clock     Clock         // nil means real time
}

const (
	sessionPrefix = "yumdrake-runner-logcheck-"
	// DefaultPollEvery is how often the log is read.
	DefaultPollEvery = 15 * time.Second
	// readOverlap is how far before the previous read's start the next window
	// reaches: the delay CloudWatch may have between an event's timestamp and
	// showing it that is still counted.
	readOverlap = 2 * time.Minute
	// readFailureLimit is how long reads may fail in a row before the leg fails.
	readFailureLimit = 2 * time.Minute
	// settle is how long after the end of the watch the last read begins:
	// events stamped inside the watch that CloudWatch shows up to this much
	// later are counted, and later ones are not seen.
	settle = time.Minute
	// maxShown and maxLineChars cap what of the log reaches the leg log.
	maxShown     = 5
	maxLineChars = 300
	maxPages     = 1000
)

// progress is the leg's checkpoint.
type progress struct {
	// StartedAt is when the leg started: the watch counts from it.
	StartedAt time.Time `json:"started_at"`
	// Groups are the log groups read, resolved once.
	Groups []manifest.LogGroup `json:"groups,omitempty"`
	// ReadFrom is when the last complete read began; zero before the first.
	ReadFrom time.Time `json:"read_from,omitzero"`
	// Count is the matching events counted so far, Shown how many of them were
	// written to the leg log.
	Count int `json:"count"`
	Shown int `json:"shown"`
	// Seen are the ids of counted events whose timestamp is still inside the
	// next read's window, with that timestamp in milliseconds.
	Seen map[string]int64 `json:"seen,omitempty"`
}

// Result is the leg's result: only the count, never text of the log.
type Result struct {
	Matches int `json:"matches"`
}

type executor struct{ d Deps }

// New returns the "log-check" executor.
func New(d Deps) runner.Executor {
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config, _ string) Clients { return NewClients(cfg, options) }
	}
	if d.PollEvery <= 0 {
		d.PollEvery = DefaultPollEvery
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	return &executor{d: d}
}

// leg is one execution of the step.
type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	service manifest.Service
	plan    manifest.StepPlan
	state   progress
	// clients caches the AWS clients by region.
	clients  map[string]Clients
	max      int
	notSaved queue.Outcome
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, clients: map[string]Clients{}}
	var m manifest.Manifest
	found := json.Unmarshal(task.Run.Manifest, &m) == nil
	if found {
		found = false
		for _, s := range m.Services {
			if s.Name == task.Leg.Service {
				l.service, found = s, true
				break
			}
		}
	}
	if !found {
		env.Log("error", "The run's manifest has no entry for this service.")
		return l.end("failed", "the run's manifest has no entry for this service", "")
	}
	if task.Step != nil {
		for _, planned := range l.service.Steps {
			if planned.Name == task.Step.Name {
				l.plan = planned
			}
		}
	}
	if l.plan.Unreadable || l.plan.Use != "log-check" || l.plan.Pattern == "" || l.plan.Watch <= 0 {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	l.max = l.plan.MaxMatches

	if _, err := env.Resume(&l.state); err != nil {
		env.Log("error", "The leg's saved progress could not be read.")
		return l.end("unknown", "could not read the leg's saved progress", resolve.ErrorDetail("reading progress", err))
	}
	if l.state.StartedAt.IsZero() {
		if env.CancelRequested(ctx) {
			env.Log("warn", "Cancelled before anything was read.")
			return l.end("cancelled", "cancelled before the log was read", "")
		}
		// The watch counts from here, also when the groups take a while to find.
		l.state.StartedAt = x.d.Clock.Now()
		if out := l.checkpoint(); out != nil {
			return *out
		}
	}
	if len(l.state.Groups) == 0 {
		if out := l.findGroups(); out != nil {
			return *out
		}
		if out := l.checkpoint(); out != nil {
			return *out
		}
	}
	return l.watch()
}

func (l *leg) end(state, short, detail string) queue.Outcome {
	result, _ := json.Marshal(Result{Matches: l.state.Count})
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail, Result: result}
}

func (l *leg) stopped(state, short, detail string) *queue.Outcome {
	out := l.end(state, short, detail)
	return &out
}

func (l *leg) checkpoint() *queue.Outcome {
	if err := l.env.Checkpoint(l.ctx, l.state); err != nil {
		l.env.Log("error", "Progress could not be saved.")
		return l.stopped("unknown", "could not save progress", resolve.ErrorDetail("saving progress", err))
	}
	return nil
}

// clientsIn returns the clients for the run's account in region.
func (l *leg) clientsIn(region string) (Clients, error) {
	if c, ok := l.clients[region]; ok {
		return c, nil
	}
	cfg, err := l.x.d.AWS(l.ctx, l.task.Run.AWSAccount, region, sessionPrefix+strconv.FormatInt(l.task.Run.ID, 10))
	if err != nil {
		return Clients{}, err
	}
	c := l.x.d.Clients(cfg, region)
	l.clients[region] = c
	return c, nil
}

func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

func groupNames(groups []manifest.LogGroup) string {
	names := make([]string, len(groups))
	for i, g := range groups {
		names[i] = g.Group
	}
	return strings.Join(names, ", ")
}

// findGroups settles which log groups the leg reads: the pinned ones, or those
// of the service's current task definition.
func (l *leg) findGroups() *queue.Outcome {
	if !l.plan.LogsFromTaskDefinition {
		l.state.Groups = dedupe(l.plan.LogGroups)
		if len(l.state.Groups) == 0 {
			l.env.Log("error", "The plan names no log group to read.")
			return l.stopped("failed", "no log group to watch: the plan names none", "")
		}
		return nil
	}
	ref, err := awsx.ParseECSService(l.service.ECSService)
	if err != nil {
		l.env.Log("error", "The service identifier in the manifest is not usable.")
		return l.stopped("failed", "the service identifier in the manifest is not usable", "")
	}
	clock := l.x.d.Clock
	for since := clock.Now(); ; {
		groups, err := l.taskDefinitionGroups(ref)
		if err == nil {
			l.state.Groups = groups
			break
		}
		if l.ctx.Err() != nil {
			l.env.Log("warn", "Stopped while looking for the log groups; the outcome is not known.")
			return l.stopped("unknown", "stopped while looking for the log groups", "")
		}
		if !retryable(err) {
			l.env.Log("error", "The service's task definition could not be read ("+resolve.ErrorCode(err)+"); waiting would not help.")
			return l.stopped("failed", "could not read the service's task definition: "+resolve.ErrorCode(err), resolve.ErrorDetail("ecs:DescribeTaskDefinition", err))
		}
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancelled while looking for the log groups.")
			return l.stopped("cancelled", "cancelled while looking for the log groups", "")
		}
		if clock.Now().Sub(since) >= readFailureLimit {
			l.env.Log("error", "The service's task definition could not be read for "+readFailureLimit.String()+" ("+resolve.ErrorCode(err)+").")
			return l.stopped("failed", "could not read the service's task definition for "+readFailureLimit.String(), resolve.ErrorDetail("ecs:DescribeTaskDefinition", err))
		}
		_ = clock.Sleep(l.ctx, l.x.d.PollEvery)
	}
	if len(l.state.Groups) == 0 {
		l.env.Log("error", "The service's task definition has no container that logs with the awslogs driver.")
		return l.stopped("failed", "no log group to watch: the service's task definition has no container that logs with the awslogs driver", "")
	}
	l.env.Log("info", "Watching log groups: "+groupNames(l.state.Groups)+".")
	return nil
}

func (l *leg) taskDefinitionGroups(ref awsx.ECSServiceRef) ([]manifest.LogGroup, error) {
	clients, err := l.clientsIn(ref.Region)
	if err != nil {
		return nil, err
	}
	callCtx, cancel := l.callContext()
	defer cancel()
	described, err := clients.ECS.DescribeServices(callCtx, &ecs.DescribeServicesInput{Cluster: aws.String(ref.Cluster), Services: []string{ref.Service}})
	if err != nil {
		return nil, err
	}
	if len(described.Services) == 0 || aws.ToString(described.Services[0].TaskDefinition) == "" {
		return nil, fmt.Errorf("the service was not found")
	}
	definition, err := clients.ECS.DescribeTaskDefinition(callCtx, &ecs.DescribeTaskDefinitionInput{TaskDefinition: described.Services[0].TaskDefinition})
	if err != nil {
		return nil, err
	}
	if definition.TaskDefinition == nil {
		return nil, fmt.Errorf("the task definition was not found")
	}
	return resolve.AwslogsGroups(definition.TaskDefinition, ref.Region), nil
}

func dedupe(groups []manifest.LogGroup) []manifest.LogGroup {
	seen := map[manifest.LogGroup]bool{}
	var out []manifest.LogGroup
	for _, g := range groups {
		if g.Group != "" && !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	return out
}

// errTooMany is what a read returns once the count is above max; errNotSaved
// when the progress could not be checkpointed (the outcome is in l.notSaved).
var (
	errTooMany  = errors.New("more matching lines than allowed")
	errNotSaved = errors.New("progress could not be saved")
)

// watch reads until the count is above max, or the watch has passed and a read
// that began after it has been made.
func (l *leg) watch() queue.Outcome {
	clock := l.x.d.Clock
	finish := l.state.StartedAt.Add(l.plan.Watch)
	lastRead := finish.Add(settle)
	var failingSince time.Time
	for {
		if l.ctx.Err() != nil {
			l.env.Log("warn", "Stopped while watching; the outcome is not known.")
			return l.end("unknown", "stopped while watching the log", "")
		}
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", fmt.Sprintf("Cancelled; %d matching lines were counted so far.", l.state.Count))
			return l.end("cancelled", "cancelled while watching the log", "")
		}
		now := clock.Now()
		err := l.readAll(finish)
		switch {
		case err == nil:
			failingSince = time.Time{}
			l.state.ReadFrom = now
			l.prune()
			if out := l.checkpoint(); out != nil {
				return *out
			}
			if !now.Before(lastRead) {
				l.env.Log("ok", fmt.Sprintf("%d log lines matched %q in %s over %s, at most %d allowed.", l.state.Count, l.plan.Pattern, groupNames(l.state.Groups), l.plan.Watch, l.max))
				return l.end("succeeded", "", "")
			}
		case errors.Is(err, errTooMany):
			return l.tooMany()
		case errors.Is(err, errNotSaved):
			return l.notSaved
		case l.ctx.Err() != nil:
			continue // reported at the top of the loop
		case !retryable(err):
			reason := permanentReason(err)
			l.env.Log("error", "The log could not be read ("+reason+"); waiting would not help.")
			return l.end("failed", "could not read the log: "+reason, resolve.ErrorDetail("logs:FilterLogEvents", err))
		default:
			if failingSince.IsZero() {
				failingSince = now
				l.env.Log("warn", "The log could not be read ("+resolve.ErrorCode(err)+"); trying again.")
			}
			if now.Sub(failingSince) >= readFailureLimit {
				l.env.Log("error", "The log could not be read for "+readFailureLimit.String()+"; the step cannot say whether the pattern matched.")
				return l.end("failed", "could not read the log for "+readFailureLimit.String(), resolve.ErrorDetail("logs:FilterLogEvents", err))
			}
		}
		wait := l.x.d.PollEvery
		if until := lastRead.Sub(clock.Now()); until > 0 && until < wait {
			wait = until // the last read is made as soon as the watch has settled
		}
		_ = clock.Sleep(l.ctx, wait)
	}
}

func (l *leg) tooMany() queue.Outcome {
	short := fmt.Sprintf("%d log lines matched \"%s\" in %s, more than the %d allowed", l.state.Count, l.plan.Pattern, groupNames(l.state.Groups), l.max)
	l.env.Log("error", short+".")
	return l.end("failed", short, "")
}

// permanentError marks a failure of the step's own reading that repeating
// cannot cure.
type permanentError struct{ msg string }

func (e permanentError) Error() string { return e.msg }

// permanentReason names why a read failed for good: the step's own words, or
// the service's error code.
func permanentReason(err error) string {
	var permanent permanentError
	if errors.As(err, &permanent) {
		return permanent.msg
	}
	if code := resolve.ErrorCode(err); code != "" {
		return code
	}
	return "RequestFailed"
}

// retryable says whether a failed read is worth repeating: throttling, server
// trouble and transport errors are; any other error code of the service
// (an invalid pattern, access denied, a missing log group) is not.
func retryable(err error) bool {
	var permanent permanentError
	if errors.As(err, &permanent) {
		return false
	}
	var response *awshttp.ResponseError
	if errors.As(err, &response) && response.HTTPStatusCode() >= 500 {
		return true
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		if api.ErrorFault() == smithy.FaultServer {
			return true
		}
		code := api.ErrorCode()
		for _, part := range []string{"Throttl", "RequestLimitExceeded", "ServiceUnavailable", "InternalFailure", "InternalServer", "RequestTimeout", "SlowDown", "TooManyRequests"} {
			if strings.Contains(code, part) {
				return true
			}
		}
		return false
	}
	if response != nil {
		return false
	}
	return true
}

// readAll reads every log group, for the window from a little before the
// previous read began to the end of the watch.
func (l *leg) readAll(finish time.Time) error {
	from := l.state.StartedAt
	if !l.state.ReadFrom.IsZero() {
		if start := l.state.ReadFrom.Add(-readOverlap); start.After(from) {
			from = start
		}
	}
	for _, group := range l.state.Groups {
		if err := l.readGroup(group, from.UnixMilli(), finish.UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}

// readGroup pages through the matching events of one log group in the window.
func (l *leg) readGroup(group manifest.LogGroup, from, to int64) error {
	clients, err := l.clientsIn(group.Region)
	if err != nil {
		return err
	}
	var token *string
	for page := 0; ; page++ {
		if page >= maxPages {
			return permanentError{"the log has more pages than the step reads"}
		}
		callCtx, cancel := l.callContext()
		out, err := clients.Logs.FilterLogEvents(callCtx, &cloudwatchlogs.FilterLogEventsInput{
			LogGroupName: aws.String(group.Group), FilterPattern: aws.String(l.plan.Pattern),
			StartTime: aws.Int64(from), EndTime: aws.Int64(to), NextToken: token,
		})
		cancel()
		if err != nil {
			return err
		}
		counted := false
		for _, event := range out.Events {
			if event.EventId == nil {
				return permanentError{"a log event came without an id"}
			}
			key := group.Region + "|" + group.Group + "|" + aws.ToString(event.EventId)
			if _, dup := l.state.Seen[key]; dup {
				continue
			}
			if l.state.Seen == nil {
				l.state.Seen = map[string]int64{}
			}
			l.state.Seen[key] = aws.ToInt64(event.Timestamp)
			l.state.Count++
			counted = true
			if l.state.Shown < maxShown {
				l.state.Shown++
				l.env.Log("info", fmt.Sprintf("Match %d: %s", l.state.Shown, plainLine(aws.ToString(event.Message))))
			}
		}
		if counted {
			if out := l.checkpoint(); out != nil {
				l.notSaved = *out
				return errNotSaved
			}
		}
		if l.state.Count > l.max {
			return errTooMany
		}
		if out.NextToken == nil {
			return nil
		}
		token = out.NextToken
	}
}

// prune forgets the events the next window will not return.
func (l *leg) prune() {
	next := l.state.ReadFrom.Add(-readOverlap)
	if next.Before(l.state.StartedAt) {
		next = l.state.StartedAt
	}
	cut := next.UnixMilli()
	for key, ts := range l.state.Seen {
		if ts < cut {
			delete(l.state.Seen, key)
		}
	}
}

// plainLine makes one line of the log safe to show: line breaks become spaces,
// other control characters, format characters (bidi controls, zero-width marks) and bytes that are not valid UTF-8 are dropped, and
// a line over maxLineChars characters is cut there and ends with an ellipsis.
func plainLine(message string) string {
	var b strings.Builder
	chars := 0
	for i, r := range strings.TrimRight(message, "\r\n") {
		if r == utf8.RuneError {
			if _, size := utf8.DecodeRuneInString(message[i:]); size == 1 {
				continue
			}
		}
		if r == '\n' || r == '\r' {
			r = ' '
		}
		if (r < 0x20 && r != '\t') || (r >= 0x7f && r <= 0x9f) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if chars == maxLineChars {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		chars++
	}
	return b.String()
}
