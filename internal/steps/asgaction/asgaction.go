// Package asgaction is the "asg-action" step: stop, start, resize or refresh
// the Auto Scaling groups that the service's asg tags select.
//
// The plan pinned the groups by name. The executor acts only on that set: when
// a fresh listing by the same tags differs, the leg fails ("changed since
// planning") and calls nothing.
//
// stop records the group's min, max and desired in the yumdrake:resume tag
// before it lowers min and desired to 0 (the order ecs-shutdown uses, so a
// crash never loses the sizes), and start puts them back and removes the tag
// once the instances are in service. A group that already looks stopped keeps
// the record it has. Every change goes through Env.Do under a name that is not
// "update-service" or "put-config", so a run of these steps is not offered a
// Restore. After a crash the executor finds out what happened by asking AWS: a
// change is made again only when the live state still lacks it. A change that
// may have been applied never ends a leg "failed" (its locks would be released).
//
// Log lines and outcomes name AWS failures by error code and request id; AWS
// error messages are not copied.
//
// IAM actions called: autoscaling:DescribeAutoScalingGroups,
// autoscaling:UpdateAutoScalingGroup, autoscaling:CreateOrUpdateTags,
// autoscaling:DeleteTags, autoscaling:StartInstanceRefresh and
// autoscaling:DescribeInstanceRefreshes.
package asgaction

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
	"github.com/aws/aws-sdk-go-v2/service/autoscaling"
	astypes "github.com/aws/aws-sdk-go-v2/service/autoscaling/types"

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
	opTag          = "tag-group"
	opUpdate       = "update-group"
	opUntag        = "untag-group"
	opStartRefresh = "start-refresh"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	// readFailureLimit is how long reads may fail in a row before the outcome is unknown.
	readFailureLimit = 2 * time.Minute
	// refreshClockSkew lets an adopted refresh have started a little before the
	// operation was recorded, as clocks differ.
	refreshClockSkew = time.Minute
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
	Groups int `json:"groups"`
}

type executor struct{ d Deps }

// New returns the "asg-action" executor.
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

// stopPlan is the leg's checkpoint for a stop: the record to save for each
// group, nil for a group that needs none. A later attempt uses it instead of
// reading the live state again, which by then may be half lowered.
type stopPlan struct {
	Records map[string]*resumestate.GroupRecord `json:"records"`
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
	names   []string // the pinned group names, sorted
	live    map[string]manifest.PinnedGroup
	// pending holds the keys of the operations an earlier attempt left intended
	// and this attempt has not yet reconciled against AWS.
	pending      map[string]bool
	cancelLogged bool
	// started is when the leg began; timeout counts from it for the throttle
	// backoff and the waits alike.
	started time.Time
	// changed is set once a change of this attempt went through.
	changed bool
	// minWanted is the min a started group must show before its wait can pass.
	minWanted map[string]int32
	lastOp    store.Op // the operation of the last ensure
	// targets and refreshes remember what each group is waited on for.
	targets   map[string]int32 // group -> InService instances wanted
	refreshes map[string]string
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: x.d.DefaultTimeout, pending: map[string]bool{},
		targets: map[string]int32{}, refreshes: map[string]string{}, started: x.d.Clock.Now(), minWanted: map[string]int32{}}
	if task.Step != nil && task.Step.Timeout > 0 {
		l.timeout = task.Step.Timeout
	}
	if !l.readPlan() || l.plan.Unreadable || l.plan.Region == "" || len(l.plan.Groups) == 0 {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	for _, group := range l.plan.Groups {
		l.names = append(l.names, group.Name)
	}
	sort.Strings(l.names)
	if !slices.Contains([]string{"start", "stop", "refresh", "set"}, l.plan.Do) {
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
		return l.end("cancelled", "cancelled before the groups were changed", "")
	}

	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, l.plan.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)

	// The groups the tags select now must be the groups the plan pinned.
	found, err := l.find()
	switch {
	case errors.As(err, new(*resolve.UnreadableRecordError)):
		var unreadable *resolve.UnreadableRecordError
		_ = errors.As(err, &unreadable)
		short := unreadable.Error()
		env.Log("error", fmt.Sprintf("Group %s has a %s tag that cannot be read; nothing was changed.", unreadable.Group, resumestate.ResumeTagKey))
		return l.end("failed", short, "nothing was changed")
	case err != nil:
		return *l.readFailed("listing of the groups", resolve.APIOf(err, "autoscaling:DescribeAutoScalingGroups"), err)
	}
	l.live = make(map[string]manifest.PinnedGroup, len(found))
	var liveNames []string
	for _, group := range found {
		l.live[group.Name] = group
		liveNames = append(liveNames, group.Name)
	}
	sort.Strings(liveNames)
	if !slices.Equal(liveNames, l.names) {
		short := fmt.Sprintf("the groups changed since planning: %d found, %d planned", len(liveNames), len(l.names))
		env.Log("error", short+"; nothing was changed.")
		return l.end("failed", short, "nothing was changed")
	}

	switch l.plan.Do {
	case "stop":
		return l.stop()
	case "start":
		return l.start()
	case "set":
		return l.set()
	default:
		return l.refresh()
	}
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

// --- reads --------------------------------------------------------------------------

// callContext bounds one AWS call, so a stalled connection cannot hold the leg.
func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

// find lists the groups the plan's tags select now.
func (l *leg) find() (found []manifest.PinnedGroup, err error) {
	// A throttled read is asked again; it says nothing about the groups.
	err = resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) error {
		found, err = resolve.FindGroups(ctx, l.cl.AutoScaling, spec.TagSelector{Region: l.plan.Region, Tags: l.plan.Tags})
		return err
	})
	return found, err
}

// describe reads the pinned groups by name.
func (l *leg) describe() (map[string]astypes.AutoScalingGroup, error) {
	groups := make(map[string]astypes.AutoScalingGroup, len(l.names))
	var token *string
	for {
		callCtx, cancel := l.callContext()
		page, err := l.cl.AutoScaling.DescribeAutoScalingGroups(callCtx, &autoscaling.DescribeAutoScalingGroupsInput{AutoScalingGroupNames: l.names, NextToken: token})
		cancel()
		if err != nil {
			return nil, err
		}
		for _, group := range page.AutoScalingGroups {
			groups[aws.ToString(group.AutoScalingGroupName)] = group
		}
		if page.NextToken == nil || aws.ToString(page.NextToken) == "" {
			return groups, nil
		}
		token = page.NextToken
	}
}

// describeNow is describe for the reads that decide whether a change is still
// to be made; a throttled one is asked again.
func (l *leg) describeNow() (groups map[string]astypes.AutoScalingGroup, err error) {
	err = resolve.Retry(l.ctx, 4, time.Second, func(context.Context) error {
		groups, err = l.describe()
		return err
	})
	return groups, err
}

func inService(group astypes.AutoScalingGroup) int32 {
	var n int32
	for _, instance := range group.Instances {
		if instance.LifecycleState == astypes.LifecycleStateInService {
			n++
		}
	}
	return n
}

func tagOf(group astypes.AutoScalingGroup, key string) (string, bool) {
	for _, tag := range group.Tags {
		if aws.ToString(tag.Key) == key {
			return aws.ToString(tag.Value), true
		}
	}
	return "", false
}

// --- the four actions -----------------------------------------------------------------

func (l *leg) stop() queue.Outcome {
	var plan stopPlan
	found, err := l.env.Resume(&plan)
	if err != nil {
		l.env.Log("error", "The leg's saved progress could not be read.")
		return l.end("unknown", "could not read the leg's saved progress", resolve.ErrorDetail("reading progress", err))
	}
	if !found {
		plan = stopPlan{Records: map[string]*resumestate.GroupRecord{}}
		for _, name := range l.names {
			group := l.live[name]
			// A group whose min and desired are already 0 looks stopped: what
			// it recorded is kept, and without a record there is nothing to do.
			if group.Min == 0 && group.Desired == 0 {
				continue
			}
			plan.Records[name] = &resumestate.GroupRecord{Min: group.Min, Max: group.Max, Desired: group.Desired, RunID: l.task.Run.ID}
		}
		// Every record is encoded before the first change, so a group whose
		// sizes cannot be recorded stops the leg while nothing has changed yet.
		for _, name := range l.names {
			if record := plan.Records[name]; record != nil {
				if _, err := resumestate.EncodeGroupRecord(*record); err != nil {
					l.env.Log("error", fmt.Sprintf("The sizes of group %s cannot be recorded; nothing was changed.", name))
					return l.end("failed", fmt.Sprintf("the sizes of group %q cannot be recorded", name), "nothing was changed")
				}
			}
		}
		if out := l.checkpoint(plan); out != nil {
			return *out
		}
	}
	for _, name := range l.names {
		if plan.Records[name] == nil {
			l.env.Log("ok", fmt.Sprintf("Group %s already has min and desired at 0; nothing was changed for it.", name))
		}
	}
	if len(l.ops) == 0 && l.env.CancelRequested(l.ctx) && len(plan.Records) > 0 {
		l.env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the groups were changed", "")
	}
	for _, name := range l.names {
		record := plan.Records[name]
		if record == nil {
			continue
		}
		value, err := resumestate.EncodeGroupRecord(*record)
		if err != nil {
			l.env.Log("error", "The record to save is not valid: "+err.Error())
			return l.end("failed", "the record to save is not valid", err.Error())
		}
		if out := l.tag(name, value); out != nil {
			return *out
		}
		if out := l.update(name, aws.Int32(0), nil, aws.Int32(0)); out != nil {
			return *out
		}
	}
	for _, name := range l.names {
		l.targets[name] = 0
	}
	return l.wait(func(group astypes.AutoScalingGroup, _ string) bool { return len(group.Instances) == 0 },
		"still had instances")
}

func (l *leg) start() queue.Outcome {
	type restore struct {
		name   string
		record *manifest.GroupSizes
	}
	var restores []restore
	// Every group is checked before the first change, so a group that cannot be
	// started stops the leg while nothing has changed yet.
	for _, name := range l.names {
		group := l.live[name]
		if group.Recorded == nil && group.Desired == 0 && l.plan.Count == 0 {
			short := fmt.Sprintf("nothing recorded the sizes of group %q, and the step has no count", name)
			l.env.Log("error", short+"; nothing was changed.")
			return l.end("failed", short, "nothing was changed")
		}
	}
	for _, name := range l.names {
		group := l.live[name]
		switch {
		case group.Recorded != nil:
			sizes := group.Recorded
			if out := l.update(name, sizes.Min, sizes.Max, sizes.Desired); out != nil {
				return *out
			}
			l.targets[name] = *sizes.Desired
			l.minWanted[name] = aws.ToInt32(sizes.Min)
			restores = append(restores, restore{name, sizes})
		case group.Desired > 0:
			l.env.Log("ok", fmt.Sprintf("Group %s has nothing recorded and already wants %d instances; it was left alone.", name, group.Desired))
		default:
			count := int32(l.plan.Count) //nolint:gosec // count is at most 10000
			if out := l.update(name, nil, nil, aws.Int32(count)); out != nil {
				return *out
			}
			l.targets[name] = count
		}
	}
	// A scaling policy may move desired while the leg waits: the wait is for the
	// instances the group wants now, not for the number that was put back.
	desiredSeen := map[string]bool{}
	if out := l.waitOut(func(group astypes.AutoScalingGroup, name string) bool {
		if _, started := l.targets[name]; !started {
			return true
		}
		// A read that still shows the sizes from before the update (desired 0)
		// must not count as "all in service". Once desired above 0 has shown, a
		// later 0 is a scaling policy's and counts.
		desired := aws.ToInt32(group.DesiredCapacity)
		if desired > 0 {
			desiredSeen[name] = true
		}
		if l.targets[name] > 0 && ((desired == 0 && !desiredSeen[name]) || desired < l.minWanted[name]) {
			return false
		}
		return inService(group) == desired
	}, "still did not have all instances in service"); out != nil {
		return *out
	}
	for _, restored := range restores {
		if out := l.untag(restored.name); out != nil {
			return *out
		}
	}
	l.env.Log("ok", fmt.Sprintf("%d groups started.", len(l.names)))
	return l.finish()
}

func (l *leg) set() queue.Outcome {
	set := l.plan.Set
	if set == nil {
		l.env.Log("error", "The step's plan has no sizes to set.")
		return l.end("failed", "the step's plan has no sizes to set", "")
	}
	// The sizes are applied to each group's present ones, which may differ from
	// what the plan saw: they must still keep min <= desired <= max.
	for _, name := range l.names {
		group := l.live[name]
		lo, hi, want := pick(set.Min, group.Min), pick(set.Max, group.Max), pick(set.Desired, group.Desired)
		var short string
		switch {
		case lo > want:
			short = fmt.Sprintf("group %q: min %d is above desired %d", name, lo, want)
		case want > hi:
			short = fmt.Sprintf("group %q: desired %d is above max %d", name, want, hi)
		}
		if short != "" {
			l.env.Log("error", short+"; nothing was changed.")
			return l.end("failed", short, "nothing was changed")
		}
	}
	for _, name := range l.names {
		if out := l.update(name, set.Min, set.Max, set.Desired); out != nil {
			return *out
		}
	}
	if out := l.waitOut(func(group astypes.AutoScalingGroup, name string) bool {
		if set.Desired != nil && aws.ToInt32(group.DesiredCapacity) != *set.Desired {
			return false
		}
		return inService(group) == aws.ToInt32(group.DesiredCapacity)
	}, "still did not have all instances in service"); out != nil {
		return *out
	}
	return l.finish()
}

func pick(given *int32, current int32) int32 {
	if given != nil {
		return *given
	}
	return current
}

func (l *leg) refresh() queue.Outcome {
	for _, name := range l.names {
		if out := l.startRefresh(name); out != nil {
			return *out
		}
	}
	return l.waitRefreshes()
}

func (l *leg) finish() queue.Outcome {
	out := l.end("succeeded", "", "")
	out.Result, _ = json.Marshal(Result{Groups: len(l.names)})
	return out
}

// --- the changes ----------------------------------------------------------------------

// tag writes the group's yumdrake:resume tag, not propagated to its instances.
func (l *leg) tag(name, value string) *queue.Outcome {
	needed := func() (bool, error) {
		groups, err := l.describeNow()
		if err != nil {
			return false, err
		}
		current, _ := tagOf(groups[name], resumestate.ResumeTagKey)
		return current != value, nil
	}
	return l.ensure(opTag, name, "saving of the sizes on group "+name, "autoscaling:CreateOrUpdateTags",
		map[string]string{"group": name, "value": value}, true, needed,
		func(ctx context.Context) (any, error) {
			_, err := l.cl.AutoScaling.CreateOrUpdateTags(ctx, &autoscaling.CreateOrUpdateTagsInput{Tags: []astypes.Tag{{
				ResourceId: aws.String(name), ResourceType: aws.String("auto-scaling-group"),
				Key: aws.String(resumestate.ResumeTagKey), Value: aws.String(value), PropagateAtLaunch: aws.Bool(false),
			}}})
			return map[string]string{"value": value}, err
		})
}

// untag removes the yumdrake:resume tag once the sizes are back.
func (l *leg) untag(name string) *queue.Outcome {
	needed := func() (bool, error) {
		groups, err := l.describeNow()
		if err != nil {
			return false, err
		}
		_, present := tagOf(groups[name], resumestate.ResumeTagKey)
		return present, nil
	}
	return l.ensure(opUntag, name, "removal of the saved sizes from group "+name, "autoscaling:DeleteTags",
		map[string]string{"group": name}, true, needed,
		func(ctx context.Context) (any, error) {
			_, err := l.cl.AutoScaling.DeleteTags(ctx, &autoscaling.DeleteTagsInput{Tags: []astypes.Tag{{
				ResourceId: aws.String(name), ResourceType: aws.String("auto-scaling-group"), Key: aws.String(resumestate.ResumeTagKey),
			}}})
			return map[string]string{"removed": resumestate.ResumeTagKey}, err
		})
}

// update sets the sizes that are given (nil is left as it is), when the group
// does not have them yet.
func (l *leg) update(name string, lo, hi, want *int32) *queue.Outcome {
	needed := func() (bool, error) {
		groups, err := l.describeNow()
		if err != nil {
			return false, err
		}
		group := groups[name]
		differs := func(given *int32, current *int32) bool { return given != nil && *given != aws.ToInt32(current) }
		return differs(lo, group.MinSize) || differs(hi, group.MaxSize) || differs(want, group.DesiredCapacity), nil
	}
	intent := map[string]any{"group": name, "min": lo, "max": hi, "desired": want}
	return l.ensure(opUpdate, name, "change of the sizes of group "+name, "autoscaling:UpdateAutoScalingGroup", intent, true, needed,
		func(ctx context.Context) (any, error) {
			_, err := l.cl.AutoScaling.UpdateAutoScalingGroup(ctx, &autoscaling.UpdateAutoScalingGroupInput{
				AutoScalingGroupName: aws.String(name), MinSize: lo, MaxSize: hi, DesiredCapacity: want,
			})
			return intent, err
		})
}

// startRefresh starts one instance refresh of the group with its defaults. An
// interrupted start is settled by looking for a refresh that began after the
// leg's own attempt did, and adopting it instead of starting another.
func (l *leg) startRefresh(name string) *queue.Outcome {
	key := l.key(opStartRefresh, name)
	needed := func() (bool, error) {
		if !l.pending[key] {
			return true, nil
		}
		since := l.opTime(key).Add(-refreshClockSkew)
		callCtx, cancel := l.callContext()
		defer cancel()
		page, err := l.cl.AutoScaling.DescribeInstanceRefreshes(callCtx, &autoscaling.DescribeInstanceRefreshesInput{AutoScalingGroupName: aws.String(name)})
		if err != nil {
			return false, err
		}
		for _, refresh := range page.InstanceRefreshes {
			if refresh.StartTime != nil && !refresh.StartTime.Before(since) {
				l.refreshes[name] = aws.ToString(refresh.InstanceRefreshId)
				return false, nil
			}
		}
		return true, nil
	}
	out := l.ensure(opStartRefresh, name, "start of an instance refresh of group "+name, "autoscaling:StartInstanceRefresh",
		map[string]string{"group": name}, false, needed,
		func(ctx context.Context) (any, error) {
			started, err := l.cl.AutoScaling.StartInstanceRefresh(ctx, &autoscaling.StartInstanceRefreshInput{AutoScalingGroupName: aws.String(name)})
			if err != nil {
				return nil, err
			}
			l.refreshes[name] = aws.ToString(started.InstanceRefreshId)
			return map[string]string{"refresh_id": l.refreshes[name]}, nil
		})
	if out != nil {
		return out
	}
	if l.refreshes[name] == "" { // an earlier attempt's operation finished: its result names the refresh
		var result struct {
			RefreshID string `json:"refresh_id"`
		}
		_ = json.Unmarshal(l.lastOp.Result, &result)
		l.refreshes[name] = result.RefreshID
	}
	if l.refreshes[name] == "" {
		l.env.Log("error", "The refresh that was started for group "+name+" could not be identified.")
		return l.stopped("unknown", "could not identify the refresh of group "+name, "")
	}
	return nil
}

// --- waiting --------------------------------------------------------------------------

// waitOut waits until done holds for every group. It returns nil when it does.
func (l *leg) waitOut(done func(group astypes.AutoScalingGroup, name string) bool, phrase string) *queue.Outcome {
	out := l.wait(done, phrase)
	if out.State == "succeeded" {
		return nil
	}
	return &out
}

// wait polls the groups until done holds for each, or the timeout passes.
// phrase finishes the timeout message: "2 groups <phrase> after 10m0s".
func (l *leg) wait(done func(group astypes.AutoScalingGroup, name string) bool, phrase string) queue.Outcome {
	clock := l.x.d.Clock
	start := l.started
	var failingSince time.Time
	failing := false
	for {
		if l.ctx.Err() != nil {
			return l.interrupted()
		}
		l.noteCancel()
		groups, err := l.describe()
		switch {
		case err != nil && l.ctx.Err() != nil:
			return l.interrupted()
		case err != nil:
			if !failing {
				failing, failingSince = true, clock.Now()
				l.env.Log("warn", fmt.Sprintf("The groups could not be read (%s); trying again.", codeOf(err)))
			}
			if clock.Now().Sub(failingSince) >= readFailureLimit {
				l.env.Log("error", "The groups could not be read for "+readFailureLimit.String()+"; the outcome is not known.")
				return l.end("unknown", "could not read the groups for "+readFailureLimit.String(), resolve.ErrorDetail(resolve.APIOf(err, "autoscaling:DescribeAutoScalingGroups"), err))
			}
		default:
			failing = false
			var waiting []string
			for _, name := range l.names {
				group, ok := groups[name]
				if !ok {
					short := fmt.Sprintf("group %q is gone", name)
					l.env.Log("error", short)
					return l.end("failed", short, "")
				}
				if !done(group, name) {
					waiting = append(waiting, name)
				}
			}
			if len(waiting) == 0 {
				return l.end("succeeded", "", "")
			}
			if clock.Now().Sub(start) > l.timeout {
				short := fmt.Sprintf("%s %s after %s", counted(len(waiting)), phrase, l.timeout)
				l.env.Log("error", short+": "+strings.Join(waiting, ", "))
				return l.end("failed", short, strings.Join(waiting, ", "))
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return l.interrupted()
		}
	}
}

func counted(n int) string {
	if n == 1 {
		return "1 group"
	}
	return fmt.Sprintf("%d groups", n)
}

// waitRefreshes polls the started refreshes until each ends.
func (l *leg) waitRefreshes() queue.Outcome {
	clock := l.x.d.Clock
	start := l.started
	var failingSince time.Time
	failing := false
	for {
		if l.ctx.Err() != nil {
			return l.interrupted()
		}
		l.noteCancel()
		var waiting []string
		var err error
		for _, name := range l.names {
			var status astypes.InstanceRefreshStatus
			status, err = l.refreshStatus(name)
			if err != nil {
				break
			}
			switch status {
			case astypes.InstanceRefreshStatusSuccessful:
				continue
			case astypes.InstanceRefreshStatusFailed, astypes.InstanceRefreshStatusCancelled,
				astypes.InstanceRefreshStatusRollbackSuccessful, astypes.InstanceRefreshStatusRollbackFailed:
				short := fmt.Sprintf("the refresh of group %q ended %s", name, status)
				l.env.Log("error", short)
				return l.end("failed", short, "")
			}
			waiting = append(waiting, name)
		}
		switch {
		case err != nil && l.ctx.Err() != nil:
			return l.interrupted()
		case err != nil:
			if !failing {
				failing, failingSince = true, clock.Now()
				l.env.Log("warn", fmt.Sprintf("The refreshes could not be read (%s); trying again.", codeOf(err)))
			}
			if clock.Now().Sub(failingSince) >= readFailureLimit {
				l.env.Log("error", "The refreshes could not be read for "+readFailureLimit.String()+"; the outcome is not known.")
				return l.end("unknown", "could not read the refreshes for "+readFailureLimit.String(), resolve.ErrorDetail("autoscaling:DescribeInstanceRefreshes", err))
			}
		default:
			failing = false
			if len(waiting) == 0 {
				l.env.Log("ok", fmt.Sprintf("%d groups refreshed.", len(l.names)))
				return l.finish()
			}
			if clock.Now().Sub(start) > l.timeout {
				short := fmt.Sprintf("%s still refreshing after %s", counted(len(waiting)), l.timeout)
				l.env.Log("error", short+": "+strings.Join(waiting, ", "))
				return l.end("failed", short, strings.Join(waiting, ", "))
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return l.interrupted()
		}
	}
}

func (l *leg) refreshStatus(name string) (astypes.InstanceRefreshStatus, error) {
	callCtx, cancel := l.callContext()
	defer cancel()
	page, err := l.cl.AutoScaling.DescribeInstanceRefreshes(callCtx, &autoscaling.DescribeInstanceRefreshesInput{
		AutoScalingGroupName: aws.String(name), InstanceRefreshIds: []string{l.refreshes[name]},
	})
	if err != nil {
		return "", err
	}
	for _, refresh := range page.InstanceRefreshes {
		if aws.ToString(refresh.InstanceRefreshId) == l.refreshes[name] {
			return refresh.Status, nil
		}
	}
	return "", errors.New("the refresh was not in the answer")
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

// isThrottle reports whether err is AWS asking the caller to slow down; Auto
// Scaling answers that with HTTP 400 (Throttling), so on a read it is retried,
// never taken as a refusal. The codes are the AWS SDK's own list.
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

// key is the key of the operation name for a group, the same on every attempt.
func (l *leg) key(name, group string) string {
	return name + ":" + strconv.FormatInt(l.task.Leg.ID, 10) + ":" + group
}

// ensure makes one change that is safe to repeat. needed reads the live state
// and says whether the change is still to be made: it is asked before the first
// attempt (the change may already be in place) and again when an earlier
// attempt left the change intended and unrecorded, in which case the change is
// repeated under a retry key only if the live state still lacks it.
func (l *leg) ensure(name, group, label, api string, intent any, repeatable bool, needed func() (bool, error), call func(ctx context.Context) (any, error)) *queue.Outcome {
	key := l.key(name, group)
	todo, err := needed()
	if err != nil {
		return l.readFailed(label, api, err)
	}
	if !todo {
		delete(l.pending, key)
		l.env.Log("info", "The "+label+" is already in place.")
		return nil
	}
	a, inPlace, out := l.persist(name, key, intent, repeatable, needed, call, label, api)
	if out != nil {
		return out
	}
	if inPlace {
		// Found in place after a throttled try: one of its tries made the change.
		delete(l.pending, key)
		l.changed = true
		return nil
	}
	if errors.Is(a.err, runner.ErrAmbiguous) {
		todo, err = needed()
		if err != nil {
			return l.readFailed("interrupted "+label, api, err)
		}
		delete(l.pending, key)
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
	delete(l.pending, key)
	l.lastOp = a.op
	l.changed = l.changed || a.fnRan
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
				return a, false, l.stopped("cancelled", "cancelled before the groups were changed", "")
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
	l.env.Log("error", fmt.Sprintf("The state needed for the %s could not be read (%s).", what, code))
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	return l.stopped(state, "could not read the groups' state: "+code, resolve.ErrorDetail(api, err))
}

// --- helpers ----------------------------------------------------------------------

// opTime is when the operation with this key was first recorded, or the zero
// time when there is none.
func (l *leg) opTime(key string) time.Time {
	for _, op := range l.ops {
		if op.Key == key {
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

func (l *leg) checkpoint(v any) *queue.Outcome {
	if err := l.env.Checkpoint(l.ctx, v); err != nil {
		l.env.Log("error", "Progress could not be saved.")
		return l.stopped("unknown", "could not save progress", resolve.ErrorDetail("saving progress", err))
	}
	return nil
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
	return l.end("unknown", "stopped while waiting for the groups", "")
}
