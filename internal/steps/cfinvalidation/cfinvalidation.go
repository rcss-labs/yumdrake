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
	InvalidationID string   `json:"invalidation_id"`
	Distribution   string   `json:"distribution"`
	Paths          []string `json:"paths"`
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
	account, ok := spec.DistributionAccount(plan.Distribution)
	id, _ := spec.DistributionID(plan.Distribution)
	if !ok || len(plan.Paths) == 0 {
		return end("failed", "the plan's distribution or paths are not usable", plan.Distribution)
	}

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
	deadline := st.Started.Add(timeout)
	cfg, err := x.d.AWS(ctx, account, region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", "Could not get credentials for account "+account+".")
		return end("failed", "could not get credentials for account "+account, resolve.ErrorDetail("sign-in", err))
	}
	l := &leg{x: x, ctx: ctx, env: env, task: task, api: x.d.API(cfg), distribution: id, paths: sortedPaths(plan.Paths), deadline: deadline, timeout: timeout}
	invalidationID, out := l.create()
	if out != nil {
		return *out
	}
	return l.wait(invalidationID)
}

// state is what the leg checkpoints: when the step first started.
type state struct {
	Started time.Time `json:"started"`
}

type leg struct {
	x            *executor
	ctx          context.Context
	env          runner.Env
	task         queue.Claimed
	api          API
	distribution string
	paths        []string
	deadline     time.Time
	timeout      time.Duration
}

func (l *leg) reference() string {
	return callerReference(l.task.Run.ID, l.task.Step.Name, l.task.Leg.Service, l.distribution, l.paths)
}

// created is what the create operation records.
type created struct {
	ID string `json:"invalidation_id"`
}

// create asks CloudFront for the invalidation, through Env.Do. Asking again
// with the same reference is safe, so an interrupted attempt simply asks again.
func (l *leg) create() (string, *queue.Outcome) {
	key := opCreate + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	intent := map[string]any{"distribution": l.distribution, "paths": l.paths, "reference": l.reference()}
	var fnErr error
	fnRan, refused := false, false
	run := func(key string) (string, error) {
		fnRan, refused, fnErr = false, false, nil
		op, err := l.env.Do(l.ctx, opCreate, key, intent, func() (any, error) {
			fnRan = true
			id, err := l.request()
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
		l.env.Log("warn", "An earlier attempt may have asked for the invalidation; asking again with the same reference, which returns the same invalidation.")
		id, err = run(fmt.Sprintf("%s:retry-%d", key, l.task.Leg.Attempt))
	}
	switch {
	case err == nil:
		return id, nil
	case errors.Is(err, runner.ErrPreviouslyFailed):
		l.env.Log("error", "An earlier attempt's request was refused and is not repeated.")
		out := end("failed", "an earlier attempt's request was refused", "")
		return "", &out
	case refused:
		code := resolve.ErrorCode(fnErr)
		if code == "InvalidationBatchAlreadyExists" {
			l.env.Log("error", "CloudFront already has an invalidation with this reference for other paths; nothing was created.")
			out := end("failed", "CloudFront already has an invalidation with this reference but different paths (InvalidationBatchAlreadyExists); nothing was created", resolve.ErrorDetail("cloudfront:CreateInvalidation", fnErr))
			return "", &out
		}
		l.env.Log("error", "CloudFront refused the invalidation ("+code+"); nothing was created.")
		out := end("failed", code+" from CloudFront: the invalidation was refused", resolve.ErrorDetail("cloudfront:CreateInvalidation", fnErr))
		return "", &out
	case !fnRan:
		l.env.Log("error", "The request could not be recorded.")
		out := end("unknown", "could not record the request", resolve.ErrorDetail("recording the request", err))
		return "", &out
	}
	l.env.Log("error", "It is not known whether CloudFront made the invalidation.")
	out := end("unknown", "could not confirm the invalidation", resolve.ErrorDetail("cloudfront:CreateInvalidation", fnErr))
	return "", &out
}

// request makes the CreateInvalidation call. TooManyInvalidationsInProgress
// means nothing was created: it is asked again after a growing wait until the
// deadline.
func (l *leg) request() (string, error) {
	clock := l.x.d.Clock
	backoff := firstBackoff
	for {
		callCtx, cancel := context.WithTimeout(l.ctx, resolve.CallTimeout)
		out, err := l.api.CreateInvalidation(callCtx, &cloudfront.CreateInvalidationInput{
			DistributionId: aws.String(l.distribution),
			InvalidationBatch: &cftypes.InvalidationBatch{
				CallerReference: aws.String(l.reference()),
				Paths:           &cftypes.Paths{Quantity: aws.Int32(int32(len(l.paths))), Items: l.paths}, //nolint:gosec // bounded by the parser's list limit
			},
		})
		cancel()
		if err == nil {
			if out.Invalidation == nil || aws.ToString(out.Invalidation.Id) == "" {
				return "", fmt.Errorf("%w: CloudFront answered without an invalidation id", runner.ErrMaybeApplied)
			}
			l.env.Log("info", fmt.Sprintf("CloudFront has invalidation %s for %d paths on distribution %s.", aws.ToString(out.Invalidation.Id), len(l.paths), l.distribution))
			return aws.ToString(out.Invalidation.Id), nil
		}
		tooMany := resolve.ErrorCode(err) == "TooManyInvalidationsInProgress"
		lost := !tooMany && !isRefusal(err) && !errors.Is(err, runner.ErrMaybeApplied) && l.ctx.Err() == nil
		if (!tooMany && !lost) || !clock.Now().Add(backoff).Before(l.deadline) {
			return "", err
		}
		if tooMany {
			l.env.Log("warn", fmt.Sprintf("CloudFront has too many invalidations in progress; trying again in %s.", backoff))
		} else {
			l.env.Log("warn", fmt.Sprintf("CloudFront did not answer (%s); asking again with the same reference in %s.", resolve.ErrorCode(err), backoff))
		}
		if err := clock.Sleep(l.ctx, backoff); err != nil {
			return "", err
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// wait polls the invalidation until it is Completed.
func (l *leg) wait(id string) queue.Outcome {
	clock := l.x.d.Clock
	last := ""
	for {
		callCtx, cancel := context.WithTimeout(l.ctx, resolve.CallTimeout)
		out, err := l.api.GetInvalidation(callCtx, &cloudfront.GetInvalidationInput{DistributionId: aws.String(l.distribution), Id: aws.String(id)})
		cancel()
		switch {
		case err != nil && isRefusal(err):
			l.env.Log("error", "The invalidation "+id+" was created, but CloudFront refused to say how it is doing ("+resolve.ErrorCode(err)+").")
			return end("failed", "invalidation "+id+" was created but its status cannot be read", resolve.ErrorDetail("cloudfront:GetInvalidation", err))
		case err != nil:
			l.env.Log("warn", "Could not read invalidation "+id+" ("+resolve.ErrorCode(err)+"); trying again.")
		case out.Invalidation != nil && aws.ToString(out.Invalidation.Status) == "Completed":
			l.env.Log("ok", fmt.Sprintf("Invalidation %s of %s is complete.", id, strings.Join(l.paths, ", ")))
			raw, _ := json.Marshal(Result{InvalidationID: id, Distribution: l.distribution, Paths: l.paths}) // plain strings cannot fail to encode
			return queue.Outcome{State: "succeeded", Result: raw}
		case out.Invalidation != nil:
			if status := aws.ToString(out.Invalidation.Status); status != last {
				last = status
				l.env.Log("info", "Invalidation "+id+" is "+status+"; waiting for it to complete.")
			}
		}
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancelled while waiting; invalidation "+id+" carries on in CloudFront.")
			return end("cancelled", "cancelled while waiting for invalidation "+id, "the invalidation was already made and is not stopped")
		}
		if !clock.Now().Add(l.x.d.PollEvery).Before(l.deadline) || l.ctx.Err() != nil {
			l.env.Log("error", "Invalidation "+id+" did not complete in time.")
			return end("failed", "the invalidation did not complete within "+l.timeout.String(), "it may still complete: invalidation "+id+" was made and CloudFront has not finished it")
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return end("failed", "stopped before the invalidation completed", "invalidation "+id+" was made and may still complete")
		}
	}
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
