// Package cforigin is the "cf-origin" step: it points one cache behaviour of a
// CloudFront distribution at another origin (blue to green, say) and waits
// until the distribution is deployed. Its generated restore action,
// "restore-cf-origin", points the behaviour back, and only while the behaviour
// still uses the origin the run set.
//
// CloudFront replaces the whole configuration on an update, so the step reads
// the configuration, changes the target origin of the one behaviour in the copy
// it was given and sends that back with the version (ETag) it was read at. A
// field the step did not touch is therefore sent exactly as it was read.
//
// The version is the guard. The plan pinned the version it read; the step
// refuses to go on when the distribution is at another version (somebody
// changed it since the plan), and every update carries the version the step
// based its decision on, so a change between the read and the update is
// refused by CloudFront (PreconditionFailed). The one version that is also
// accepted is the one an earlier cf-origin step of the same run left on the
// same distribution (its result records it): the second of two steps on one
// distribution sees the first one's new version.
//
// An update whose answer is lost is looked at, not assumed: when the behaviour
// now uses the new origin the step goes on to waiting; when it still uses the
// old one at the version the update was sent with, the update is sent once
// more with that same version; anything else ends the leg unknown.
//
// IAM actions called: cloudfront:GetDistributionConfig, cloudfront:GetDistribution
// and cloudfront:UpdateDistribution on the distribution. Failure text carries
// the AWS error code and request id only.
package cforigin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	region        = "us-east-1" // CloudFront's API is global and signed in us-east-1

	changedShort = "the distribution changed since the run was planned"
)

// opUpdate is the name of the operation that switches the origin; the engine
// reads it to offer a restore.
var opUpdate = engine.OriginOperations[0]

// API is the part of the CloudFront client the step uses. *cloudfront.Client
// satisfies it.
type API interface {
	GetDistributionConfig(ctx context.Context, in *cloudfront.GetDistributionConfigInput, opts ...func(*cloudfront.Options)) (*cloudfront.GetDistributionConfigOutput, error)
	UpdateDistribution(ctx context.Context, in *cloudfront.UpdateDistributionInput, opts ...func(*cloudfront.Options)) (*cloudfront.UpdateDistributionOutput, error)
	GetDistribution(ctx context.Context, in *cloudfront.GetDistributionInput, opts ...func(*cloudfront.Options)) (*cloudfront.GetDistributionOutput, error)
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
	// PollEvery is how often the distribution's status is read; default 5s.
	PollEvery time.Duration
	// DefaultTimeout bounds a leg whose step has no timeout; default 20m.
	DefaultTimeout time.Duration
}

// Result is the leg's result. ETag is the version the leg's own update left
// the configuration at; it is empty when the leg changed nothing, so that a
// later step of the run accepts only a version this leg made.
type Result struct {
	Distribution string `json:"distribution"`
	Behaviour    string `json:"behaviour"`
	From         string `json:"from"`
	To           string `json:"to"`
	Changed      bool   `json:"changed"`
	ETag         string `json:"etag,omitempty"`
}

type executor struct {
	d       Deps
	restore bool
}

func withDefaults(d Deps) Deps {
	if d.API == nil {
		options := d.Options
		d.API = func(cfg aws.Config) API {
			return newSDKAPI(cloudfront.NewFromConfig(cfg, func(o *cloudfront.Options) {
				if options.EndpointURL != "" {
					o.BaseEndpoint = aws.String(options.EndpointURL)
				}
			}))
		}
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = spec.DefaultOriginTimeout
	}
	return d
}

// New returns the "cf-origin" executor.
func New(d Deps) runner.Executor { return &executor{d: withDefaults(d)} }

// NewRestore returns the "restore-cf-origin" executor. It takes the same Deps as New.
func NewRestore(d Deps) runner.Executor { return &executor{d: withDefaults(d), restore: true} }

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// work is what one leg switches, from the plan.
type work struct {
	arn, id, account string
	behaviour        string
	// expect is the origin the behaviour must use for the switch to be made;
	// target the origin it is switched to.
	expect, target string
	// pinned is the version of the configuration the plan read.
	pinned string
	// unchanged says the plan saw the behaviour already using target.
	unchanged bool
	// sourceRun is the run a restore undoes.
	sourceRun int64
}

func (x *executor) workOf(plan manifest.StepPlan) (work, bool) {
	account, ok := spec.DistributionAccount(plan.Distribution)
	id, _ := spec.DistributionID(plan.Distribution)
	if !ok {
		return work{}, false
	}
	w := work{arn: plan.Distribution, id: id, account: account}
	if x.restore {
		pin := plan.RestoreCFOrigin
		if pin == nil || pin.Behaviour == "" || pin.BackTo == "" || pin.SetOrigin == "" || pin.ETag == "" {
			return work{}, false
		}
		w.behaviour, w.expect, w.target, w.pinned, w.sourceRun = pin.Behaviour, pin.SetOrigin, pin.BackTo, pin.ETag, pin.SourceRun
		return w, true
	}
	pin := plan.CFOrigin
	if pin == nil || pin.Behaviour == "" || pin.Now == "" || pin.Target == "" || pin.ETag == "" {
		return work{}, false
	}
	w.behaviour, w.expect, w.target, w.pinned, w.unchanged = pin.Behaviour, pin.Now, pin.Target, pin.ETag, pin.Unchanged
	return w, true
}

// state is what the leg checkpoints: when the step first started.
type state struct {
	Started time.Time `json:"started"`
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		env.Log("error", "The run's manifest could not be read.")
		return end("failed", "the run's manifest could not be read", "")
	}
	var plan manifest.StepPlan
	found := false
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
	w, ok := x.workOf(plan)
	if !ok {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return end("failed", "the run's plan has no usable entry for this step", "")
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
	cfg, err := x.d.AWS(ctx, w.account, region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", "Could not get credentials for account "+w.account+".")
		return end("failed", "could not get credentials for account "+w.account, resolve.ErrorDetail("sign-in", err))
	}
	l := &leg{x: x, ctx: ctx, env: env, task: task, api: x.d.API(cfg), w: w, deadline: st.Started.Add(timeout), timeout: timeout, siblings: siblingsOf(m, task, plan, w)}
	etag, changed, out := l.switchOrigin()
	if out != nil {
		return *out
	}
	if !changed {
		return l.finish(false, "")
	}
	return l.wait(etag)
}

// sibling is another leg of the run that may have changed the same distribution.
type sibling struct{ step, service string }

// siblingsOf lists the other legs of the run with the same action on the same
// distribution.
func siblingsOf(m manifest.Manifest, task queue.Claimed, own manifest.StepPlan, w work) []sibling {
	var out []sibling
	for _, service := range m.Services {
		for _, p := range service.Steps {
			if p.Use != own.Use || (p.Name == own.Name && service.Name == task.Leg.Service) {
				continue
			}
			if account, ok := spec.DistributionAccount(p.Distribution); ok {
				if id, _ := spec.DistributionID(p.Distribution); account == w.account && id == w.id {
					out = append(out, sibling{step: p.Name, service: service.Name})
				}
			}
		}
	}
	return out
}

type leg struct {
	x        *executor
	ctx      context.Context
	env      runner.Env
	task     queue.Claimed
	api      API
	w        work
	deadline time.Time
	timeout  time.Duration
	siblings []sibling
}

// live is the configuration as CloudFront holds it now, with its version.
type live struct {
	config *cftypes.DistributionConfig
	etag   string
}

func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

// read reads the configuration. A failed read is an outcome: failed when
// nothing was changed by this leg, unknown when an update may have been made.
func (l *leg) read(changedMaybe bool) (*live, *queue.Outcome) {
	ctx, cancel := l.callContext()
	out, err := l.api.GetDistributionConfig(ctx, &cloudfront.GetDistributionConfigInput{Id: aws.String(l.w.id)})
	cancel()
	if err == nil && (out.DistributionConfig == nil || aws.ToString(out.ETag) == "") {
		err = errors.New("cloudfront:GetDistributionConfig answered without a configuration")
	}
	if err != nil {
		l.env.Log("error", "The configuration of distribution "+l.w.id+" could not be read ("+resolve.ErrorCode(err)+").")
		state, short := "failed", "could not read the configuration of the distribution"
		if changedMaybe {
			state, short = "unknown", "could not confirm the update: the configuration of the distribution could not be read"
		}
		o := end(state, short, resolve.ErrorDetail("cloudfront:GetDistributionConfig", err))
		return nil, &o
	}
	return &live{config: out.DistributionConfig, etag: aws.ToString(out.ETag)}, nil
}

// current is the origin the behaviour uses in the live configuration.
func (v *live) current(behaviour string) (string, bool) {
	if field := resolve.BehaviourTarget(v.config, behaviour); field != nil {
		return aws.ToString(*field), true
	}
	return "", false
}

func (l *leg) changed(detail string) *queue.Outcome {
	l.env.Log("error", "The distribution is not as it was when the run was planned; nothing was changed.")
	o := end("failed", changedShort, detail)
	return &o
}

// accepted says whether version is one this leg may base its update on: the
// version the plan read, or one an earlier step of the run left on the same
// distribution.
func (l *leg) accepted(version string) bool {
	if version == l.w.pinned {
		return true
	}
	for _, s := range l.siblings {
		raw, found, err := l.env.LegResult(l.ctx, s.step, s.service)
		if err != nil || !found {
			continue
		}
		var res Result
		if json.Unmarshal(raw, &res) == nil && res.ETag != "" && res.ETag == version {
			l.env.Log("info", "The distribution is at the version step "+s.step+" left.")
			return true
		}
	}
	return false
}

// updates are the leg's operations that switch the origin, in order.
func (l *leg) updates() ([]store.Op, *queue.Outcome) {
	ops, err := l.env.Ops(l.ctx)
	if err != nil {
		l.env.Log("error", "The leg's earlier operations could not be read.")
		o := end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
		return nil, &o
	}
	var out []store.Op
	for _, op := range ops {
		if op.Name == opUpdate {
			out = append(out, op)
		}
	}
	return out, nil
}

// switchOrigin makes the switch, or finds it made. changed is false when there
// was nothing to do; etag is the version the switch left.
func (l *leg) switchOrigin() (etag string, changed bool, out *queue.Outcome) {
	for {
		updates, out := l.updates()
		if out != nil {
			return "", false, out
		}
		var done, intended, failed []store.Op
		for _, u := range updates {
			switch u.State {
			case "done":
				done = append(done, u)
			case "failed":
				failed = append(failed, u)
			default:
				intended = append(intended, u)
			}
		}
		switch {
		case len(done) > 0:
			// The update was made and recorded; the leg only has to wait.
			l.env.Log("info", "The update was made by an earlier attempt; waiting for the distribution.")
			var got updated
			_ = json.Unmarshal(done[0].Result, &got)
			return got.ETag, true, nil
		case len(failed) > 0:
			l.env.Log("error", "An earlier attempt's update was refused and is not repeated.")
			o := end("failed", "an earlier attempt's update was refused", "")
			return "", false, &o
		case len(intended) > 0:
			etag, changed, resent, out := l.reconcile(updates, intended[len(intended)-1])
			if out != nil || !resent {
				return etag, changed, out
			}
			continue // the update was sent again: look at what became of it
		}
		etag, changed, again, out := l.fresh()
		if again {
			continue // the answer was lost: look at what became of the update
		}
		return etag, changed, out
	}
}

// reconcile looks at the distribution after an update whose answer never came.
// resent is true when it sent the update once more, and the caller has to look
// again.
func (l *leg) reconcile(updates []store.Op, last store.Op) (etag string, changed, resent bool, out *queue.Outcome) {
	l.env.Log("warn", "An earlier update may have been made; reading the configuration before doing anything.")
	v, out := l.read(true)
	if out != nil {
		return "", false, false, out
	}
	current, found := v.current(l.w.behaviour)
	var intent struct {
		IfMatch string `json:"if_match"`
	}
	_ = json.Unmarshal(last.Intent, &intent)
	switch {
	case found && current == l.w.target:
		l.env.Log("ok", fmt.Sprintf("Behaviour %q already uses origin %q: the earlier update went through.", l.w.behaviour, l.w.target))
		return "", true, false, nil // the version read now may hold somebody else's edit: record none
	case found && current == l.w.expect && intent.IfMatch != "" && v.etag == intent.IfMatch && len(updates) < 2:
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancelled; the earlier update did not go through.")
			o := end("cancelled", "cancelled before the origin was switched", "the earlier update was not applied")
			return "", false, false, &o
		}
		l.env.Log("warn", "The earlier update did not go through and the configuration is as it was; sending it once more with the same version.")
		_, _, out := l.send(v, updates)
		if out != nil {
			return "", false, false, out
		}
		return "", false, true, nil
	}
	l.env.Log("error", "It is not known whether the origin was switched.")
	o := end("unknown", "could not confirm the update of the distribution",
		fmt.Sprintf("behaviour %q now uses origin %q at version %s; the update was sent at version %s", l.w.behaviour, current, v.etag, intent.IfMatch))
	return "", false, false, &o
}

// fresh is the first look at the distribution: nothing was sent before.
// again is true when the update was sent and its answer never came.
func (l *leg) fresh() (etag string, changed, again bool, out *queue.Outcome) {
	v, out := l.read(false)
	if out != nil {
		return "", false, false, out
	}
	w := l.w
	current, found := v.current(w.behaviour)
	if !found {
		l.env.Log("error", "Behaviour "+w.behaviour+" is not in the distribution any more.")
		o := end("failed", fmt.Sprintf("behaviour %q no longer exists in distribution %s", w.behaviour, w.id), "")
		return "", false, false, &o
	}
	if resolve.TargetKind(v.config, w.target) == "" {
		l.env.Log("error", "Origin "+w.target+" is not in the distribution any more.")
		o := end("failed", fmt.Sprintf("origin %q no longer exists in distribution %s", w.target, w.id), "it has "+resolve.TargetsText(v.config))
		return "", false, false, &o
	}
	if current == w.target && (l.x.restore || w.unchanged) {
		l.env.Log("ok", fmt.Sprintf("Behaviour %q already uses origin %q; nothing was changed.", w.behaviour, w.target))
		return "", false, false, nil
	}
	if current != w.expect {
		if l.x.restore {
			short := fmt.Sprintf("behaviour %q uses origin %q now, not origin %q that run #%d set: it was changed since, so it was left as it is", w.behaviour, current, w.expect, w.sourceRun)
			l.env.Log("error", short+".")
			o := end("failed", short, "")
			return "", false, false, &o
		}
		return "", false, false, l.changed(fmt.Sprintf("behaviour %q uses origin %q now, the plan saw origin %q", w.behaviour, current, w.expect))
	}
	if !l.accepted(v.etag) {
		return "", false, false, l.changed(fmt.Sprintf("the configuration is at version %s, the plan read version %s: plan again", v.etag, w.pinned))
	}
	if l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before anything was changed.")
		o := end("cancelled", "cancelled before anything was changed", "")
		return "", false, false, &o
	}
	etag, applied, out := l.send(v, nil)
	if out != nil {
		return "", false, false, out
	}
	return etag, applied, !applied, nil
}

// updated is what the update operation records.
type updated struct {
	ETag string `json:"etag"`
}

// send sends the update: v's configuration with the target origin of the
// behaviour changed, and nothing else, under the version v was read at.
// applied is false when no answer came (the caller reconciles); out is set
// when the update was refused or could not be recorded.
func (l *leg) send(v *live, earlier []store.Op) (etag string, applied bool, out *queue.Outcome) {
	w := l.w
	key := opUpdate + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	if len(earlier) > 0 {
		key += ":resend"
	}
	intent := map[string]string{"distribution": w.arn, "behaviour": w.behaviour, "from": w.expect, "to": w.target, "if_match": v.etag}
	var fnErr error
	fnRan, refused := false, false
	var lossy *LossyConfigError
	op, err := l.env.Do(l.ctx, opUpdate, key, intent, func() (any, error) {
		fnRan = true
		// v holds the copy this read returned; only this one field is replaced.
		*resolve.BehaviourTarget(v.config, w.behaviour) = aws.String(w.target)
		ctx, cancel := l.callContext()
		defer cancel()
		res, err := l.api.UpdateDistribution(ctx, &cloudfront.UpdateDistributionInput{
			Id: aws.String(w.id), IfMatch: aws.String(v.etag), DistributionConfig: v.config,
		})
		switch {
		case err == nil:
			return updated{ETag: aws.ToString(res.ETag)}, nil
		case errors.As(err, &lossy):
			fnErr = err // nothing was sent: a plain error, so the operation is failed, not unknown
			return nil, err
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
	switch {
	case err == nil:
		var got updated
		_ = json.Unmarshal(op.Result, &got)
		l.env.Log("info", fmt.Sprintf("CloudFront accepted the switch of behaviour %q to origin %q.", w.behaviour, w.target))
		return got.ETag, true, nil
	case errors.Is(err, runner.ErrPreviouslyFailed):
		l.env.Log("error", "An earlier attempt's update was refused and is not repeated.")
		o := end("failed", "an earlier attempt's update was refused", "")
		return "", false, &o
	case lossy != nil:
		l.env.Log("error", "The SDK of this build cannot send the configuration back unchanged ("+lossy.Element+"); nothing was changed.")
		o := end("failed", lossy.Error(), "Nothing was changed. The step sends the configuration back through the AWS SDK, and this setting is newer than the SDK in this build of Yumdrake: update Yumdrake, or change the distribution by hand.")
		return "", false, &o
	case refused && isPrecondition(fnErr):
		l.env.Log("error", "CloudFront refused the update: the configuration changed after it was read; nothing was changed.")
		o := end("failed", changedShort, "the configuration was changed by somebody else after this step read it; the step changed nothing")
		return "", false, &o
	case refused:
		code := resolve.ErrorCode(fnErr)
		l.env.Log("error", "CloudFront refused the update ("+code+"); nothing was changed.")
		o := end("failed", code+" from CloudFront: the update was refused", resolve.ErrorDetail("cloudfront:UpdateDistribution", fnErr))
		return "", false, &o
	case !fnRan:
		l.env.Log("error", "The update could not be recorded.")
		o := end("unknown", "could not record the update", resolve.ErrorDetail("recording the update", err))
		return "", false, &o
	}
	l.env.Log("warn", "CloudFront did not answer the update.")
	return "", false, nil
}

// wait polls the distribution until it is Deployed.
func (l *leg) wait(etag string) queue.Outcome {
	clock := l.x.d.Clock
	w := l.w
	last := ""
	for {
		ctx, cancel := l.callContext()
		out, err := l.api.GetDistribution(ctx, &cloudfront.GetDistributionInput{Id: aws.String(w.id)})
		cancel()
		switch {
		case err != nil && isRefusal(err):
			l.env.Log("error", "The origin was switched, but CloudFront refused to say how the distribution is doing ("+resolve.ErrorCode(err)+").")
			return end("failed", "the origin was switched but the status of the distribution cannot be read", resolve.ErrorDetail("cloudfront:GetDistribution", err))
		case err != nil:
			l.env.Log("warn", "Could not read the status of distribution "+w.id+" ("+resolve.ErrorCode(err)+"); trying again.")
		case out.Distribution != nil && aws.ToString(out.Distribution.Status) == "Deployed":
			l.env.Log("ok", fmt.Sprintf("Behaviour %q of distribution %s uses origin %q and the distribution is deployed.", w.behaviour, w.id, w.target))
			return l.finish(true, etag)
		case out.Distribution != nil:
			if status := aws.ToString(out.Distribution.Status); status != last {
				last = status
				l.env.Log("info", "Distribution "+w.id+" is "+status+"; waiting for it to be deployed.")
			}
		}
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancelled while waiting; the switch was already made and stays.")
			return end("cancelled", "cancelled while waiting for the distribution to deploy",
				fmt.Sprintf("the switch of behaviour %q to origin %q was already made and is not undone", w.behaviour, w.target))
		}
		if !clock.Now().Add(l.x.d.PollEvery).Before(l.deadline) || l.ctx.Err() != nil {
			l.env.Log("error", "Distribution "+w.id+" did not finish deploying in time.")
			return end("failed", "the distribution did not finish deploying within "+l.timeout.String(),
				fmt.Sprintf("behaviour %q was switched to origin %q; CloudFront has not finished deploying the change and it may still complete", w.behaviour, w.target))
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return end("failed", "stopped before the distribution was deployed", fmt.Sprintf("behaviour %q was switched to origin %q and the change may still complete", w.behaviour, w.target))
		}
	}
}

func (l *leg) finish(changed bool, etag string) queue.Outcome {
	w := l.w
	res := Result{Distribution: w.arn, Behaviour: w.behaviour, From: w.expect, To: w.target, Changed: changed}
	if changed {
		res.ETag = etag
	}
	raw, _ := json.Marshal(res) // plain strings cannot fail to encode
	return queue.Outcome{State: "succeeded", Result: raw}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// isPrecondition reports whether err says the version sent is not the current one.
func isPrecondition(err error) bool {
	var failed *cftypes.PreconditionFailed
	var mismatch *cftypes.InvalidIfMatchVersion
	if errors.As(err, &failed) || errors.As(err, &mismatch) {
		return true
	}
	code := resolve.ErrorCode(err)
	return code == "PreconditionFailed" || code == "InvalidIfMatchVersion"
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
