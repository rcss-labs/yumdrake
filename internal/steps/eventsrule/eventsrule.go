// Package eventsrule is the "events-rule" step: switch off (disable) or on
// (enable) the EventBridge rules that the service's events tags select.
//
// disable writes the tag yumdrake:resume on each enabled rule (the value is
// the run number) and then switches the rule off; enable switches on only the
// rules that carry the tag and then removes it. So enable never touches a rule
// somebody switched off on purpose, and the tag is written before the change
// and removed after it: an interruption never loses the record.
//
// The plan pinned the rule names. The executor acts only on that set: when a
// fresh listing by the same tags differs, the leg fails ("changed since
// planning") and changes nothing. Rules an AWS service manages are never
// listed as rules to act on. Every call names the plan's event bus.
//
// Every change goes through Env.Do under a name that is not "update-service"
// or "put-config", so a run of these steps is not offered a Restore. All four
// changes (tag, switch off, switch on, untag) can be repeated safely, so after
// an interruption the executor reads the rule and makes the change again only
// when the live state still lacks it. A change that may have been applied never
// ends a leg "failed" (its locks would be released). There is nothing to wait
// for: the leg is done as soon as every call is answered.
//
// Throttling is waited out by the SDK's retryer (internal/awsx); a call it
// still gives up on ends the leg failed, and a "check again" asks again under a
// new key.
//
// Log lines and outcomes name AWS failures by error code and request id; AWS
// error messages are not copied.
//
// IAM actions called: events:ListRules, events:ListTagsForResource,
// events:DescribeRule, events:DisableRule, events:EnableRule,
// events:TagResource and events:UntagResource.
package eventsrule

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
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	ebtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Operation names. None of them is "update-service" or "put-config".
const (
	opTag     = "tag-rule"
	opDisable = "disable-rule"
	opEnable  = "enable-rule"
	opUntag   = "untag-rule"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	// maxEarlierTries bounds how many earlier throttled keys a change walks past.
	maxEarlierTries = 50
	stateDisabled   = string(ebtypes.RuleStateDisabled)
)

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an
	// account. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// Clients builds the AWS clients; nil means NewClients(cfg, Options).
	Clients func(cfg aws.Config) Clients
	Options awsx.Options
}

// Result is the leg's result.
type Result struct {
	// Rules is how many rules the step covered, Changed how many it switched.
	Rules   int `json:"rules"`
	Changed int `json:"changed"`
}

type executor struct{ d Deps }

// New returns the "events-rule" executor.
func New(d Deps) runner.Executor {
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config) Clients { return NewClients(cfg, options) }
	}
	return &executor{d: d}
}

// leg is one execution of the step for one service.
type leg struct {
	x    *executor
	ctx  context.Context
	env  runner.Env
	task queue.Claimed
	plan manifest.StepPlan
	cl   Clients
	ops  []store.Op
	// pending names the operations an earlier attempt left intended and this
	// attempt has not yet reconciled against AWS.
	pending map[string]bool
	changed int
	// refusedCall is set when the last change was definitely refused (HTTP 4xx).
	refusedCall bool
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, pending: map[string]bool{}}
	if !l.readPlan() || l.plan.Unreadable || l.plan.Region == "" || len(l.plan.Rules) == 0 {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	if !slices.Contains([]string{"disable", "enable"}, l.plan.Do) {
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
			l.pending[op.Key] = true
		}
	}
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the rules were changed", "")
	}

	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, l.plan.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)
	if l.cl.Events == nil {
		env.Log("error", "This runner has no EventBridge client.")
		return l.end("failed", "this runner has no EventBridge client", "")
	}

	// The rules the tags select now must be the rules the plan pinned.
	var live resolve.FoundRules
	err = resolve.Retry(ctx, 4, time.Second, func(ctx context.Context) (callErr error) {
		live, callErr = resolve.FindRules(ctx, l.cl.Events, spec.TagSelector{Region: l.plan.Region, Tags: l.plan.Tags, Bus: l.plan.Bus})
		return callErr
	})
	if err != nil {
		return *l.readFailed("listing of the rules", resolve.APIOf(err, "events:ListRules"), err)
	}
	planned := make([]string, len(l.plan.Rules))
	for i, rule := range l.plan.Rules {
		planned[i] = rule.Name
	}
	sort.Strings(planned)
	found := make([]string, len(live.Rules))
	for i, rule := range live.Rules {
		found[i] = rule.Name
	}
	if !slices.Equal(found, planned) {
		short := fmt.Sprintf("the rules changed since planning: %d found, %d planned", len(found), len(planned))
		env.Log("error", short+"; nothing was changed.")
		return l.end("failed", short, "nothing was changed")
	}

	for _, rule := range live.Unsupported {
		env.Log("info", fmt.Sprintf("%s is in state %s: left alone, %s.", rule.Name, rule.State, resolve.UnsupportedStateReason))
	}
	for _, rule := range live.Rules {
		var out *queue.Outcome
		if l.plan.Do == "disable" {
			out = l.disable(rule)
		} else {
			out = l.enable(rule)
		}
		if out != nil {
			return *out
		}
	}
	res := Result{Rules: len(live.Rules), Changed: l.changed}
	env.Log("ok", fmt.Sprintf("%d of %d rules %s.", l.changed, len(live.Rules), map[string]string{"disable": "switched off", "enable": "switched on"}[l.plan.Do]))
	outcome := l.end("succeeded", "", "")
	outcome.Result, _ = json.Marshal(res)
	return outcome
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

// disable writes the record on a rule that is on, then switches it off. A rule
// that is already off is left alone and gets no record, so a later enable
// never switches on what somebody switched off on purpose.
func (l *leg) disable(rule manifest.PinnedRule) *queue.Outcome {
	if rule.State == stateDisabled {
		if rule.Resume {
			l.env.Log("info", fmt.Sprintf("%s is already disabled by Yumdrake.", rule.Name))
		} else {
			l.env.Log("info", fmt.Sprintf("%s is already disabled; left as it is and not recorded.", rule.Name))
		}
		return nil
	}
	// The tag is this leg's when this attempt writes it, or when an earlier
	// attempt of the leg recorded writing it (a takeover). A tag another run
	// wrote is not.
	tagged := !rule.Resume || l.hasTagOp(rule)
	if rule.Resume {
		l.resolveTagOps(rule) // the listing shows the tag: earlier tag writes are settled
	}
	if !rule.Resume {
		tag := func(ctx context.Context) error {
			_, err := l.cl.Events.TagResource(ctx, &eventbridge.TagResourceInput{
				ResourceARN: aws.String(rule.ARN),
				Tags:        []ebtypes.Tag{{Key: aws.String(resumestate.ResumeTagKey), Value: aws.String(strconv.FormatInt(l.task.Run.ID, 10))}},
			})
			return err
		}
		needed := func() (bool, error) { _, resume, err := l.read(rule); return !resume, err }
		if out := l.ensure(opTag, rule, "tag on rule "+rule.Name, "events:TagResource", needed, tag); out != nil {
			return out
		}
		l.resolveTagOps(rule)
	}
	off := func(ctx context.Context) error {
		_, err := l.cl.Events.DisableRule(ctx, &eventbridge.DisableRuleInput{Name: aws.String(rule.Name), EventBusName: aws.String(l.plan.Bus)})
		return err
	}
	needed := func() (bool, error) { state, _, err := l.read(rule); return state != stateDisabled, err }
	l.refusedCall = false
	out := l.ensure(opDisable, rule, "disabling of rule "+rule.Name, "events:DisableRule", needed, off)
	if out != nil && l.refusedCall && tagged {
		out = l.takeTagBack(rule, out)
	}
	return out
}

// isTagOpOf says whether an operation key is a tag write of this leg for the rule.
func (l *leg) isTagOpOf(rule manifest.PinnedRule, key string) bool {
	base := fmt.Sprintf("%s:%d:%s", opTag, l.task.Leg.ID, rule.Name)
	return key == base || strings.HasPrefix(key, base+":")
}

// hasTagOp says whether an earlier attempt recorded a tag write for the rule
// (done, or intended without an answer).
func (l *leg) hasTagOp(rule manifest.PinnedRule) bool {
	for _, op := range l.ops {
		if op.Name == opTag && l.isTagOpOf(rule, op.Key) {
			return true
		}
	}
	return false
}

// resolveTagOps forgets the tag writes an earlier attempt left intended once
// the rule's tag is known to be in place, so they no longer hold a later
// failure at "unknown".
func (l *leg) resolveTagOps(rule manifest.PinnedRule) {
	for key := range l.pending {
		if l.isTagOpOf(rule, key) {
			delete(l.pending, key)
		}
	}
}

// takeTagBack removes the tag this leg wrote on a rule whose switch-off was
// definitely refused, so a rule that is still on does not carry a record that
// would make a later enable switch it on after somebody disabled it on
// purpose. It is best effort: when it fails too, the log and the failure
// detail name the rule and the tag to remove by hand.
func (l *leg) takeTagBack(rule manifest.PinnedRule, out *queue.Outcome) *queue.Outcome {
	untag := func(ctx context.Context) error {
		_, err := l.cl.Events.UntagResource(ctx, &eventbridge.UntagResourceInput{
			ResourceARN: aws.String(rule.ARN), TagKeys: []string{resumestate.ResumeTagKey},
		})
		return err
	}
	intent := map[string]string{"bus": l.plan.Bus, "rule": rule.Name}
	a := l.once(opUntag, fmt.Sprintf("%s:%d:%s:after-refusal", opUntag, l.task.Leg.ID, rule.Name), intent, untag)
	if a.err == nil {
		l.env.Log("info", fmt.Sprintf("The tag %s was taken back from rule %s, which was not switched off.", resumestate.ResumeTagKey, rule.Name))
		return out
	}
	// A call that was turned away is known not to have removed the tag; one
	// that got no answer may have.
	definite := a.refuse || a.throttled || errors.Is(a.err, runner.ErrPreviouslyFailed)
	hand := fmt.Sprintf("the tag %s could not be removed from rule %s: remove it by hand", resumestate.ResumeTagKey, rule.Name)
	if !definite {
		hand = fmt.Sprintf("the tag %s may not have been removed from rule %s: check the rule and remove the tag if it is there", resumestate.ResumeTagKey, rule.Name)
		out.State = "unknown"
	}
	l.env.Log("error", hand+".")
	detail := hand
	if out.FailureDetail != "" {
		detail = out.FailureDetail + "; " + hand
	}
	out.FailureDetail = detail
	return out
}

// enable switches on a rule that carries the record, then removes the record.
// A rule without the record is left as it is.
func (l *leg) enable(rule manifest.PinnedRule) *queue.Outcome {
	if !rule.Resume {
		if rule.State == stateDisabled {
			l.env.Log("info", fmt.Sprintf("%s is disabled but was not disabled by Yumdrake; left as it is", rule.Name))
		}
		return nil
	}
	if rule.State == stateDisabled {
		on := func(ctx context.Context) error {
			_, err := l.cl.Events.EnableRule(ctx, &eventbridge.EnableRuleInput{Name: aws.String(rule.Name), EventBusName: aws.String(l.plan.Bus)})
			return err
		}
		needed := func() (bool, error) { state, _, err := l.read(rule); return state == stateDisabled, err }
		if out := l.ensure(opEnable, rule, "enabling of rule "+rule.Name, "events:EnableRule", needed, on); out != nil {
			return out
		}
	}
	untag := func(ctx context.Context) error {
		_, err := l.cl.Events.UntagResource(ctx, &eventbridge.UntagResourceInput{
			ResourceARN: aws.String(rule.ARN), TagKeys: []string{resumestate.ResumeTagKey},
		})
		return err
	}
	needed := func() (bool, error) { _, resume, err := l.read(rule); return resume, err }
	return l.ensure(opUntag, rule, "removal of the tag on rule "+rule.Name, "events:UntagResource", needed, untag)
}

// read returns the live state of a rule and whether it carries the record. A
// throttled read is asked again.
func (l *leg) read(rule manifest.PinnedRule) (state string, resume bool, err error) {
	err = resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) error {
		described, err := l.cl.Events.DescribeRule(ctx, &eventbridge.DescribeRuleInput{Name: aws.String(rule.Name), EventBusName: aws.String(l.plan.Bus)})
		if err != nil {
			return &resolve.CallError{API: "events:DescribeRule", Err: err}
		}
		state = string(described.State)
		tags, err := l.cl.Events.ListTagsForResource(ctx, &eventbridge.ListTagsForResourceInput{ResourceARN: aws.String(rule.ARN)})
		if err != nil {
			return &resolve.CallError{API: "events:ListTagsForResource", Err: err}
		}
		resume = false
		for _, tag := range tags.Tags {
			if aws.ToString(tag.Key) == resumestate.ResumeTagKey {
				resume = true
			}
		}
		return nil
	})
	return state, resume, err
}

// --- changes through Env.Do ---------------------------------------------------------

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

// attempt is one call of Env.Do.
type attempt struct {
	err    error // from Do
	fnRan  bool
	fnErr  error // what fn returned, nil on success
	refuse bool  // fnErr is a definite refusal
	// throttled: AWS turned the call away before acting on it, after the SDK's
	// own retries; the change is safe to ask for again.
	throttled bool
	op        store.Op
}

// once makes one change through Env.Do.
func (l *leg) once(name, key string, intent any, call func(ctx context.Context) error) attempt {
	var a attempt
	op, err := l.env.Do(l.ctx, name, key, intent, func() (any, error) {
		a.fnRan = true
		callCtx, cancel := context.WithTimeout(l.ctx, resolve.CallTimeout)
		defer cancel()
		if err := call(callCtx); err != nil {
			return nil, l.classify(&a, err)
		}
		return map[string]string{"rule": fmt.Sprint(intent)}, nil
	})
	a.err, a.op = err, op
	if a.refuse && l.ctx.Err() != nil {
		a.refuse = false
	}
	return a
}

// classify marks a call's error as a throttle (not applied, ask again), a
// refusal (HTTP 4xx: AWS looked at the request and said no) or wraps it as
// maybe applied.
func (l *leg) classify(a *attempt, err error) error {
	switch {
	case isThrottle(err):
		a.throttled = true
		a.fnErr = fmt.Errorf("%s%w", throttleMarker, err)
	case isRefusal(err):
		a.fnErr, a.refuse = err, true
	default:
		a.fnErr = fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
	}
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

// isThrottle reports whether err is AWS asking the caller to slow down; the
// codes are the AWS SDK's own list.
func isThrottle(err error) bool {
	_, throttled := retry.DefaultThrottleErrorCodes[resolve.ErrorCode(err)]
	return throttled
}

// ensure makes one change that is safe to repeat. needed reads the live state
// and says whether the change is still to be made: it is asked when an earlier
// attempt left the change intended and unrecorded, and the change is repeated
// under a new key only if the live state still lacks it.
func (l *leg) ensure(name string, rule manifest.PinnedRule, label, api string, needed func() (bool, error), call func(ctx context.Context) error) *queue.Outcome {
	key := fmt.Sprintf("%s:%d:%s", name, l.task.Leg.ID, rule.Name)
	intent := map[string]string{"bus": l.plan.Bus, "rule": rule.Name}
	var a attempt
	for try := 1; try <= maxEarlierTries; try++ {
		tryKey := key
		if try > 1 {
			tryKey = fmt.Sprintf("%s:throttle-%d", key, try)
		}
		a = l.once(name, tryKey, intent, call)
		if errors.Is(a.err, runner.ErrPreviouslyFailed) && throttledBefore(a.op) {
			continue // an earlier attempt's try was throttled: ask under the next key
		}
		break
	}
	if errors.Is(a.err, runner.ErrAmbiguous) {
		todo, err := needed()
		if err != nil {
			return l.readFailed("interrupted "+label, resolve.APIOf(err, "events:DescribeRule"), err)
		}
		delete(l.pending, key)
		if !todo {
			l.env.Log("ok", "An earlier attempt's "+label+" is in place.")
			return nil
		}
		a = l.once(name, fmt.Sprintf("%s:retry-%d", key, l.task.Leg.Attempt), intent, call)
	}
	if out := l.refused(a, label, api); out != nil {
		return out
	}
	delete(l.pending, key)
	if a.fnRan {
		if name == opDisable || name == opEnable {
			l.changed++
		}
		l.env.Log("info", "Done: "+label+".")
	} else {
		l.env.Log("info", "An earlier attempt did the "+label+".")
	}
	return nil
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
		l.refusedCall = true
		code := codeOf(a.fnErr)
		l.env.Log("error", fmt.Sprintf("%s was refused (%s).", api, code))
		return l.stopped("failed", code+" on "+api, resolve.ErrorDetail(api, a.fnErr))
	case a.throttled:
		code := codeOf(a.fnErr)
		l.env.Log("error", fmt.Sprintf("%s was throttled (%s) and not made; check again to ask for it again.", api, code))
		return l.stopped("failed", code+" on "+api+": throttled, so the "+label+" was not made", resolve.ErrorDetail(api, a.fnErr))
	case !a.fnRan:
		l.env.Log("error", fmt.Sprintf("The %s could not be recorded.", label))
		return l.stopped("unknown", "could not record the "+label, resolve.ErrorDetail("recording the "+label, a.err))
	default:
		l.env.Log("error", fmt.Sprintf("It is not known whether the %s went through.", label))
		return l.stopped("unknown", "could not confirm the "+label, resolve.ErrorDetail(api, a.err))
	}
}

func (l *leg) readFailed(what, api string, err error) *queue.Outcome {
	code := codeOf(err)
	l.env.Log("error", fmt.Sprintf("The state needed for the %s could not be read (%s).", what, code))
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	return l.stopped(state, "could not read the rules' state: "+code, resolve.ErrorDetail(api, err))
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
