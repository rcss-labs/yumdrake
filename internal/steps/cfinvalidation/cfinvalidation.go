// Package cfinvalidation is the "cf-invalidation" step: it asks CloudFront to
// drop cached copies of some paths of a distribution and waits until the
// invalidation is Completed.
//
// The distribution is named by its ARN, which carries the account: the step
// signs in with that account's deployment credential in us-east-1, where the
// CloudFront API lives. The caller reference of the request is a hash of the
// run, the step, the service, the distribution and the sorted paths: one per
// leg, so a leg never adopts an invalidation another leg made before its own
// publish finished. CloudFront answers a repeated request with the same
// reference and the same paths with the invalidation it already made, so a
// lost reply is simply asked again (in the attempt, and in a takeover after
// it). The same reference with other paths is refused by CloudFront
// (InvalidationBatchAlreadyExists); the step fails with a clear reason.
//
// A step may name one distribution, or a list of them (several CDNs, possibly
// in several accounts). The step then signs in once per account, asks for the
// invalidation on every distribution first, and then waits for all of them in
// the same rounds, under one timeout counted from the first start. Each
// distribution has its own operation key (from its account and id, not its
// place in the list), so a takeover or a retried try adopts the invalidations
// already made and creates only the missing ones. One distribution failing
// does not stop the others. The leg is unknown if any distribution is unknown
// (its locks must stay), else failed if any failed, else cancelled if a person
// cancelled, else succeeded; the failure text names every distribution that did
// not succeed. A cancel while asking stops further requests, and a cancel while
// waiting stops the waiting: invalidations already made carry on in CloudFront.
//
// IAM actions called: cloudfront:CreateInvalidation and
// cloudfront:GetInvalidation on the distribution. Failure text carries the AWS
// error code and request id only.
package cfinvalidation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	opCreate      = "create-invalidation"
	sessionPrefix = "yumdrake-runner-run-"
	region        = "us-east-1" // CloudFront's API is global and signed in us-east-1

	firstBackoff = 10 * time.Second
	maxBackoff   = 2 * time.Minute
)

// API is the part of the CloudFront client the step uses. *cloudfront.Client
// satisfies it.
type API interface {
	CreateInvalidation(ctx context.Context, in *cloudfront.CreateInvalidationInput, opts ...func(*cloudfront.Options)) (*cloudfront.CreateInvalidationOutput, error)
	GetInvalidation(ctx context.Context, in *cloudfront.GetInvalidationInput, opts ...func(*cloudfront.Options)) (*cloudfront.GetInvalidationOutput, error)
}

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
	// AWS returns an SDK configuration with the deployment credentials of an account.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// API builds the CloudFront client; nil means the SDK client, pointed at
	// Options' endpoint when it names one.
	API     func(cfg aws.Config) API
	Options awsx.Options
	Clock   Clock // nil means real time
	// PollEvery is how often the invalidation is read; default 5s.
	PollEvery time.Duration
	// DefaultTimeout bounds a leg whose step has no timeout; default 15m.
	DefaultTimeout time.Duration
}

// Result is the leg's result.
type Result struct {
	InvalidationID string         `json:"invalidation_id,omitempty"`
	Distribution   string         `json:"distribution,omitempty"`
	Invalidations  []Invalidation `json:"invalidations,omitempty"`
	Paths          []string       `json:"paths"`
}

// Invalidation is one invalidation of a list of distributions.
type Invalidation struct {
	ID           string `json:"invalidation_id"`
	Distribution string `json:"distribution"`
}

type executor struct{ d Deps }

// New returns the "cf-invalidation" executor.
func New(d Deps) runner.Executor {
	if d.API == nil {
		options := d.Options
		d.API = func(cfg aws.Config) API {
			return cloudfront.NewFromConfig(cfg, func(o *cloudfront.Options) {
				if options.EndpointURL != "" {
					o.BaseEndpoint = aws.String(options.EndpointURL)
				}
			})
		}
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = 15 * time.Minute
	}
	return &executor{d: d}
}

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// callerReference is the idempotency key of the request: a short hash of the
// run, step, service, distribution and the sorted, de-duplicated paths (well
// within CloudFront's 128 characters).
func callerReference(runID int64, stepName, service, distributionID string, paths []string) string {
	sum := sha256.Sum256([]byte(strconv.FormatInt(runID, 10) + "\n" + stepName + "\n" + service + "\n" + distributionID + "\n" + strings.Join(sortedPaths(paths), "\n")))
	return "yd-" + hex.EncodeToString(sum[:10])
}

func sortedPaths(paths []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	var plan manifest.StepPlan
	found := false
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		env.Log("error", "The run's manifest could not be read.")
		return end("failed", "the run's manifest could not be read", "")
	}
	for _, service := range m.Services {
		if service.Name != task.Leg.Service {
			continue
		}
		for _, p := range service.Steps {
			if task.Step != nil && p.Name == task.Step.Name {
				plan, found = p, true
			}
		}
	}
	if !found {
		env.Log("error", "The run's plan has nothing for this step and service.")
		return end("failed", "the run's plan has no plan for this step and service", "")
	}
	if plan.Unreadable {
		env.Log("error", "The plan could not read what this step works on.")
		return end("failed", "the plan could not read what this step works on", "see the plan's failed checks")
	}
	targets, bad := planTargets(plan)
	if bad != "" || len(plan.Paths) == 0 {
		if bad == "" {
			bad = plan.Distribution
		}
		return end("failed", "the plan's distribution or paths are not usable", bad)
	}
	multi := len(plan.Distributions) > 0

	timeout := x.d.DefaultTimeout
	if task.Step.Timeout > 0 {
		timeout = task.Step.Timeout
	}
	clock := x.d.Clock

	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return end("cancelled", "cancelled before anything was changed", "")
	}
	// The timeout counts from the first start of the step: a takeover keeps the
	// deadline of the attempt before it.
	var st state
	if found, err := env.Resume(&st); err != nil {
		env.Log("error", "The leg's saved progress could not be read.")
		return end("unknown", "could not read the leg's saved progress", resolve.ErrorDetail("reading progress", err))
	} else if !found {
		st = state{}
	}
	if st.Started.IsZero() {
		st.Started = clock.Now()
		if err := env.Checkpoint(ctx, st); err != nil {
			env.Log("error", "Progress could not be saved.")
			outcome := "failed"
			if len(ops) > 0 {
				outcome = "unknown"
			}
			return end(outcome, "could not save progress", resolve.ErrorDetail("saving progress", err))
		}
	}
	l := &leg{x: x, ctx: ctx, env: env, task: task, targets: targets, multi: multi, paths: sortedPaths(plan.Paths), deadline: st.Started.Add(timeout), timeout: timeout}
	l.signIn(ops)
	if l.askForAll(ops) {
		l.waitForAll()
	}
	return l.outcome()
}

// planTargets lists what the plan names: the distributions of the list, or the
// single one. bad is the entry that cannot be used ("" when all can).
func planTargets(plan manifest.StepPlan) (targets []*target, bad string) {
	arns := plan.Distributions
	if len(arns) == 0 {
		arns = []string{plan.Distribution}
	} else if plan.Distribution != "" {
		return nil, plan.Distribution
	}
	seen := map[string]bool{}
	for _, arn := range arns {
		account, ok := spec.DistributionAccount(arn)
		id, _ := spec.DistributionID(arn)
		if !ok || seen[arn] {
			return nil, arn
		}
		seen[arn] = true
		targets = append(targets, &target{arn: arn, account: account, id: id})
	}
	return targets, ""
}

// state is what the leg checkpoints: when the step first started.
type state struct {
	Started time.Time `json:"started"`
}

// target is one distribution of the step and how far it has come.
type target struct {
	arn, account, id string
	api              API
	invalidationID   string // set once CloudFront has the invalidation
	lastStatus       string // last status logged while waiting
	// outcome is "" while the distribution is still being worked on, then
	// succeeded, failed, unknown or cancelled, with the reason for the last three.
	outcome, short, detail string
}

func (t *target) finish(state, short, detail string) {
	t.outcome, t.short, t.detail = state, short, detail
}

func (t *target) finishWith(out queue.Outcome) {
	t.finish(out.State, out.FailureShort, out.FailureDetail)
}

type leg struct {
	x        *executor
	ctx      context.Context
	env      runner.Env
	task     queue.Claimed
	targets  []*target
	multi    bool // the plan lists distributions: texts say which one they are about
	paths    []string
	deadline time.Time
	timeout  time.Duration
}

// log writes a line; for a list it says which distribution it is about.
func (l *leg) log(t *target, level, text string) {
	if l.multi {
		text = t.id + ": " + text
	}
	l.env.Log(level, text)
}

// signIn gets the deployment credentials of each distinct account once. A
// failure fails the distributions of that account only; one an earlier attempt
// may have asked for is unknown, as nothing can settle that request now.
func (l *leg) signIn(ops []store.Op) {
	type signedIn struct {
		api API
		err error
	}
	byAccount := map[string]signedIn{}
	for _, t := range l.targets {
		got, ok := byAccount[t.account]
		if !ok {
			cfg, err := l.x.d.AWS(l.ctx, t.account, region, sessionPrefix+strconv.FormatInt(l.task.Run.ID, 10))
			got = signedIn{err: err}
			if err == nil {
				got.api = l.x.d.API(cfg)
			}
			byAccount[t.account] = got
		}
		if got.err != nil {
			l.log(t, "error", "Could not get credentials for account "+t.account+".")
			outcome := "failed"
			if l.requestOpen(t, ops) {
				outcome = "unknown"
			}
			t.finish(outcome, "could not get credentials for account "+t.account, resolve.ErrorDetail("sign-in", got.err))
			continue
		}
		t.api = got.api
	}
}

func (l *leg) reference(t *target) string {
	return callerReference(l.task.Run.ID, l.task.Step.Name, l.task.Leg.Service, t.id, l.paths)
}

// operationKey names the create operation. The single distribution keeps the
// key it always had; a list's keys come from the distribution, so they do not
// depend on the order of the list.
func (l *leg) operationKey(t *target) string {
	key := opCreate + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	if l.multi {
		key += ":" + t.account + ":" + t.id
	}
	return key
}

// retryKey names the operation that asks again after an unanswered one.
func retryKey(key string, attempt int) string {
	return fmt.Sprintf("%s:retry-%d", key, attempt)
}

// requestOpen says whether the last request recorded for the distribution has
// no recorded answer, so CloudFront may have the invalidation.
func (l *leg) requestOpen(t *target, ops []store.Op) bool {
	key, open := l.operationKey(t), false
	for _, op := range ops {
		if op.Key == key || strings.HasPrefix(op.Key, key+":retry-") {
			open = op.State == "intended"
		}
	}
	return open
}

// callContext bounds one AWS call. In a list a call also gets no more than the
// step's time left, but always long enough for a normal answer.
func (l *leg) callContext() (context.Context, context.CancelFunc) {
	limit := resolve.CallTimeout
	if l.multi {
		limit = min(limit, max(l.deadline.Sub(l.x.d.Clock.Now()), minCallTimeout))
	}
	return context.WithTimeout(l.ctx, limit)
}

// askForAll asks CloudFront for every distribution's invalidation before any
// is waited for. It reports whether to go on to wait: false when a cancel
// stopped the asking.
func (l *leg) askForAll(ops []store.Op) bool {
	// What an earlier attempt recorded is settled even after a cancel: it may
	// have made the invalidation.
	recorded := map[string]bool{}
	for _, op := range ops {
		recorded[op.Key] = true
	}
	cancelled := false
	for i, t := range l.targets {
		if t.outcome != "" {
			continue
		}
		fresh := l.multi && !recorded[l.operationKey(t)]
		if fresh && !cancelled && l.env.CancelRequested(l.ctx) {
			cancelled = true
			l.env.Log("warn", "Cancelled while asking for the invalidations; no further one is asked for. Those already made carry on in CloudFront.")
		}
		if fresh && cancelled {
			t.finish("cancelled", "cancelled before the invalidation was asked for", "no invalidation was made for this distribution")
			continue
		}
		if fresh && i > 0 && !l.x.d.Clock.Now().Before(l.deadline) {
			l.log(t, "error", "The step's time was used up before the invalidation was asked for.")
			t.finish("failed", "the step's time ("+l.timeout.String()+") was used up before the invalidation was asked for", "no invalidation was made for this distribution")
			continue
		}
		// Each distribution may retry a busy CloudFront for an equal share of
		// the time left, so one that stays busy cannot use it all up before the
		// others have been asked. In a long list the share is still long enough
		// for one more try.
		waiting := 0
		for _, later := range l.targets[i:] {
			if later.outcome == "" {
				waiting++
			}
		}
		until := l.deadline
		if now := l.x.d.Clock.Now(); waiting > 1 && until.After(now) {
			share := max(until.Sub(now)/time.Duration(waiting), 2*firstBackoff)
			if shared := now.Add(share); shared.Before(until) {
				until = shared
			}
		}
		id, out := l.create(t, until)
		if out != nil {
			t.finishWith(*out)
			continue
		}
		t.invalidationID = id
	}
	if cancelled {
		for _, t := range l.targets {
			if t.outcome == "" {
				t.finish("cancelled", "cancelled; invalidation "+t.invalidationID+" was already made", "the invalidation was already made and is not stopped")
			}
		}
	}
	return !cancelled
}

// created is what the create operation records.
type created struct {
	ID string `json:"invalidation_id"`
}

// create asks CloudFront for the invalidation, through Env.Do. Asking again
// with the same reference is safe, so an interrupted attempt simply asks again.
// A busy CloudFront is retried until until.
func (l *leg) create(t *target, until time.Time) (string, *queue.Outcome) {
	key := l.operationKey(t)
	intent := map[string]any{"distribution": t.id, "paths": l.paths, "reference": l.reference(t)}
	var fnErr error
	fnRan, refused := false, false
	run := func(key string) (string, error) {
		fnRan, refused, fnErr = false, false, nil
		op, err := l.env.Do(l.ctx, opCreate, key, intent, func() (any, error) {
			fnRan = true
			id, err := l.request(t, until)
			switch {
			case err == nil:
				return created{ID: id}, nil
			case l.ctx.Err() != nil || errors.Is(err, runner.ErrMaybeApplied):
				fnErr = err
				return nil, fmt.Errorf("%w: %w", runner.ErrMaybeApplied, err)
			case isRefusal(err):
				fnErr, refused = err, true
				return nil, err
			}
			fnErr = err
			return nil, fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
		})
		if err != nil {
			return "", err
		}
		var got created
		if json.Unmarshal(op.Result, &got) != nil || got.ID == "" {
			return "", fmt.Errorf("%w: the recorded invalidation cannot be read", runner.ErrMaybeApplied)
		}
		return got.ID, nil
	}
	id, err := run(key)
	if errors.Is(err, runner.ErrAmbiguous) {
		l.log(t, "warn", "An earlier attempt may have asked for the invalidation; asking again with the same reference, which returns the same invalidation.")
		id, err = run(retryKey(key, l.task.Leg.Attempt))
	}
	switch {
	case err == nil:
		return id, nil
	case errors.Is(err, runner.ErrPreviouslyFailed):
		l.log(t, "error", "An earlier attempt's request was refused and is not repeated.")
		out := end("failed", "an earlier attempt's request was refused", "")
		return "", &out
	case refused:
		code := resolve.ErrorCode(fnErr)
		if code == "InvalidationBatchAlreadyExists" {
			l.log(t, "error", "CloudFront already has an invalidation with this reference for other paths; nothing was created.")
			out := end("failed", "CloudFront already has an invalidation with this reference but different paths (InvalidationBatchAlreadyExists); nothing was created", resolve.ErrorDetail("cloudfront:CreateInvalidation", fnErr))
			return "", &out
		}
		l.log(t, "error", "CloudFront refused the invalidation ("+code+"); nothing was created.")
		out := end("failed", code+" from CloudFront: the invalidation was refused", resolve.ErrorDetail("cloudfront:CreateInvalidation", fnErr))
		return "", &out
	case !fnRan:
		l.log(t, "error", "The request could not be recorded.")
		out := end("unknown", "could not record the request", resolve.ErrorDetail("recording the request", err))
		return "", &out
	}
	l.log(t, "error", "It is not known whether CloudFront made the invalidation.")
	out := end("unknown", "could not confirm the invalidation", resolve.ErrorDetail("cloudfront:CreateInvalidation", fnErr))
	return "", &out
}

// request makes the CreateInvalidation call. TooManyInvalidationsInProgress
// means nothing was created: it is asked again after a growing wait until the
// given time.
func (l *leg) request(t *target, until time.Time) (string, error) {
	clock := l.x.d.Clock
	backoff := firstBackoff
	for {
		callCtx, cancel := l.callContext()
		out, err := t.api.CreateInvalidation(callCtx, &cloudfront.CreateInvalidationInput{
			DistributionId: aws.String(t.id),
			InvalidationBatch: &cftypes.InvalidationBatch{
				CallerReference: aws.String(l.reference(t)),
				Paths:           &cftypes.Paths{Quantity: aws.Int32(int32(len(l.paths))), Items: l.paths}, //nolint:gosec // bounded by the parser's list limit
			},
		})
		cancel()
		if err == nil {
			if out.Invalidation == nil || aws.ToString(out.Invalidation.Id) == "" {
				return "", fmt.Errorf("%w: CloudFront answered without an invalidation id", runner.ErrMaybeApplied)
			}
			l.log(t, "info", fmt.Sprintf("CloudFront has invalidation %s for %d paths on distribution %s.", aws.ToString(out.Invalidation.Id), len(l.paths), t.id))
			return aws.ToString(out.Invalidation.Id), nil
		}
		tooMany := resolve.ErrorCode(err) == "TooManyInvalidationsInProgress"
		lost := !tooMany && !isRefusal(err) && !errors.Is(err, runner.ErrMaybeApplied) && l.ctx.Err() == nil
		if (!tooMany && !lost) || !clock.Now().Add(backoff).Before(until) {
			return "", err
		}
		if tooMany {
			l.log(t, "warn", fmt.Sprintf("CloudFront has too many invalidations in progress; trying again in %s.", backoff))
		} else {
			l.log(t, "warn", fmt.Sprintf("CloudFront did not answer (%s); asking again with the same reference in %s.", resolve.ErrorCode(err), backoff))
		}
		if err := clock.Sleep(l.ctx, backoff); err != nil {
			return "", err
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// pending lists the distributions whose invalidation is made and not finished.
func (l *leg) pending() []*target {
	var out []*target
	for _, t := range l.targets {
		if t.outcome == "" {
			out = append(out, t)
		}
	}
	return out
}

// waitForAll polls every unfinished invalidation each round and sleeps once
// per round, so the waits of several distributions do not add up.
func (l *leg) waitForAll() {
	clock := l.x.d.Clock
	for {
		l.pollRound()
		pending := l.pending()
		if len(pending) == 0 {
			return
		}
		if l.env.CancelRequested(l.ctx) {
			ids := make([]string, len(pending))
			for i, t := range pending {
				ids[i] = t.invalidationID
				t.finish("cancelled", "cancelled while waiting for invalidation "+t.invalidationID, "the invalidation was already made and is not stopped")
			}
			if l.multi {
				l.env.Log("warn", "Cancelled while waiting; invalidations "+strings.Join(ids, ", ")+" carry on in CloudFront.")
			} else {
				l.env.Log("warn", "Cancelled while waiting; invalidation "+ids[0]+" carries on in CloudFront.")
			}
			return
		}
		if !clock.Now().Add(l.x.d.PollEvery).Before(l.deadline) || l.ctx.Err() != nil {
			for _, t := range pending {
				l.log(t, "error", "Invalidation "+t.invalidationID+" did not complete in time.")
				t.finish("failed", "the invalidation did not complete within "+l.timeout.String(), "it may still complete: invalidation "+t.invalidationID+" was made and CloudFront has not finished it")
			}
			return
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			for _, t := range pending {
				t.finish("failed", "stopped before the invalidation completed", "invalidation "+t.invalidationID+" was made and may still complete")
			}
			return
		}
	}
}

// pollRound reads every unfinished invalidation once. Slow reads end the round
// early when the deadline passes or the run is cancelled. A round that starts
// after the deadline (a takeover) still reads each one, as it may be complete.
func (l *leg) pollRound() {
	clock := l.x.d.Clock
	checked := clock.Now()
	inTime := checked.Before(l.deadline)
	for _, t := range l.pending() {
		l.poll(t)
		now := clock.Now()
		if inTime && !now.Before(l.deadline) {
			return
		}
		if now.Sub(checked) >= l.x.d.PollEvery {
			checked = now
			if l.env.CancelRequested(l.ctx) {
				return
			}
		}
	}
}

// poll reads one invalidation once.
func (l *leg) poll(t *target) {
	id := t.invalidationID
	callCtx, cancel := l.callContext()
	out, err := t.api.GetInvalidation(callCtx, &cloudfront.GetInvalidationInput{DistributionId: aws.String(t.id), Id: aws.String(id)})
	cancel()
	switch {
	case err != nil && isRefusal(err):
		l.log(t, "error", "The invalidation "+id+" was created, but CloudFront refused to say how it is doing ("+resolve.ErrorCode(err)+").")
		t.finish("failed", "invalidation "+id+" was created but its status cannot be read", resolve.ErrorDetail("cloudfront:GetInvalidation", err))
	case err != nil:
		l.log(t, "warn", "Could not read invalidation "+id+" ("+resolve.ErrorCode(err)+"); trying again.")
	case out.Invalidation != nil && aws.ToString(out.Invalidation.Status) == "Completed":
		l.log(t, "ok", fmt.Sprintf("Invalidation %s of %s is complete.", id, strings.Join(l.paths, ", ")))
		t.outcome = "succeeded"
	case out.Invalidation != nil:
		if status := aws.ToString(out.Invalidation.Status); status != t.lastStatus {
			t.lastStatus = status
			l.log(t, "info", "Invalidation "+id+" is "+status+"; waiting for it to complete.")
		}
	}
}

// minCallTimeout is the least time a call of a list gets near the deadline.
const minCallTimeout = 10 * time.Second

// maxNamed is how many distributions FailureShort names; FailureDetail names all.
const maxNamed = 3

// outcome is the leg's outcome over all distributions: unknown if any is
// unknown (a failed leg would release the run's locks while a change may be in
// place), else failed if any failed, else cancelled if any was, else succeeded.
func (l *leg) outcome() queue.Outcome {
	state := "succeeded"
	rank := map[string]int{"succeeded": 0, "cancelled": 1, "failed": 2, "unknown": 3}
	for _, t := range l.targets {
		if rank[t.outcome] > rank[state] {
			state = t.outcome
		}
	}
	if !l.multi {
		t := l.targets[0]
		if state != "succeeded" {
			return end(state, t.short, t.detail)
		}
		raw, _ := json.Marshal(Result{InvalidationID: t.invalidationID, Distribution: t.id, Paths: l.paths}) // plain strings cannot fail to encode
		return queue.Outcome{State: "succeeded", Result: raw}
	}
	if state == "succeeded" {
		result := Result{Paths: l.paths}
		for _, t := range l.targets {
			result.Invalidations = append(result.Invalidations, Invalidation{ID: t.invalidationID, Distribution: t.id})
		}
		raw, _ := json.Marshal(result) // plain strings cannot fail to encode
		return queue.Outcome{State: "succeeded", Result: raw}
	}
	var named, details []string
	notSucceeded := 0
	for _, t := range l.targets {
		if t.outcome == "succeeded" {
			continue
		}
		notSucceeded++
		if len(named) < maxNamed {
			named = append(named, t.id+" ("+t.short+")")
		}
		line := t.id + ": " + t.short
		if t.detail != "" {
			line += " - " + t.detail
		}
		details = append(details, line)
	}
	short := fmt.Sprintf("%d of %d distributions did not succeed: %s", notSucceeded, len(l.targets), strings.Join(named, "; "))
	if notSucceeded > len(named) {
		short += fmt.Sprintf("; and %d more", notSucceeded-len(named))
	}
	return end(state, short, strings.Join(details, "\n"))
}

// isRefusal reports whether err is an HTTP 4xx answer.
func isRefusal(err error) bool {
	var response *awshttp.ResponseError
	status := 0
	if errors.As(err, &response) {
		status = response.HTTPStatusCode()
	} else {
		var coded interface{ HTTPStatusCode() int }
		if errors.As(err, &coded) {
			status = coded.HTTPStatusCode()
		}
	}
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout
}
