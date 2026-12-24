package ecsservice

import (
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	elbtypes "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// verify polls until the service has been healthy without a break for
// stable_for, and fails at the step's timeout with the last reason. The
// third crash of the service's deployment fails it at once: ECS replaces a
// crashed task, so a service that keeps crashing looks healthy in between. It
// only reads: it makes no change, so it never calls Env.Do, and since nothing
// can have been applied it never ends unknown.
func (l *leg) verify() queue.Outcome {
	clock := l.x.d.Clock
	stableFor := l.step.StableFor
	if stableFor <= 0 {
		stableFor = verifyStableIn
	}
	start := clock.Now()
	baseline := map[string]bool{} // tasks that had stopped before the first read
	baselined := false
	var crashed map[string]bool // the crashed tasks seen; nil before the first read
	var stableSince time.Time
	var lastReason, lastDetail, urlNote string

	for {
		if l.ctx.Err() != nil {
			l.env.Log("warn", "Stopped before the check finished.")
			return l.end("failed", "stopped before the check finished", "")
		}
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancelled; nothing was changed.")
			return l.end("cancelled", "cancelled while checking", "")
		}

		var err error
		verdict := HealthVerdict{Healthy: true}
		if !l.urlOnly {
			var h Health
			h, err = l.readHealth(baseline, &baselined)
			if err != nil {
				code := codeOf(err)
				verdict = HealthVerdict{Reason: "could not read the service's health: " + code}
				lastDetail = resolve.ErrorDetail("reading the service's health", err)
				if isRefusal(err) && !isThrottle(err) {
					l.env.Log("error", verdict.Reason)
					return l.end("failed", verdict.Reason, lastDetail)
				}
			} else {
				if newest := l.newCrash(h, &crashed); newest != nil && len(crashed) >= stoppedTaskLimit {
					short, detail := fmt.Sprintf("tasks keep stopping (%d crashed)", len(crashed)), describeStop(*newest)
					l.env.Log("error", short+": "+detail)
					return l.end("failed", short, detail)
				}
				verdict = CheckHealth(h)
				lastDetail = ""
			}
		}
		if l.probe != nil && !verdict.Fatal {
			// The URL is asked on every poll: a service that is up in ECS but not
			// answering is not healthy, and an address that must not be called ends
			// the step at once.
			uv := l.probe.check(l.ctx)
			switch {
			case uv.fatal:
				l.env.Log("error", uv.reason)
				return l.end("failed", uv.reason, uv.detail)
			case !uv.healthy && verdict.Healthy:
				verdict = HealthVerdict{Reason: uv.reason}
			case uv.healthy && uv.note != urlNote:
				urlNote = uv.note
				l.env.Log("info", uv.note+".")
			}
		}
		now := clock.Now()
		switch {
		case verdict.Fatal:
			l.env.Log("error", verdict.Reason)
			return l.end("failed", verdict.Reason, "")
		case verdict.Healthy:
			if stableSince.IsZero() {
				stableSince = now
				l.env.Log("info", "The service is healthy; confirming it stays healthy for "+stableFor.String()+".")
			}
			if now.Sub(stableSince) >= stableFor {
				l.env.Log("ok", fmt.Sprintf("%s has been healthy for %s", l.ref.Service, stableFor))
				return l.end("succeeded", "", "")
			}
		default:
			if !stableSince.IsZero() || lastReason != verdict.Reason {
				l.env.Log("warn", "Not healthy: "+verdict.Reason)
			}
			stableSince = time.Time{}
			lastReason = verdict.Reason
			if now.Sub(start) > l.timeout {
				short := fmt.Sprintf("the service was not healthy for %s within %s", stableFor, l.timeout)
				if err != nil {
					short = verdict.Reason
				}
				l.env.Log("error", short+": "+verdict.Reason)
				detail := verdict.Reason
				if lastDetail != "" {
					detail = lastDetail
				}
				return l.end("failed", short, detail)
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			l.env.Log("warn", "Stopped before the check finished.")
			return l.end("failed", "stopped before the check finished", "")
		}
	}
}

// newCrash adds the crashes of h to the ones seen and returns one that is new,
// or nil. The crashes of the first look are from before the step: they count
// towards the limit, but are not new.
func (l *leg) newCrash(h Health, seen *map[string]bool) *ecstypes.Task {
	first := *seen == nil
	if first {
		*seen = map[string]bool{}
	}
	var found *ecstypes.Task
	for _, t := range crashes(h) {
		arn := aws.ToString(t.TaskArn)
		if (*seen)[arn] {
			continue
		}
		(*seen)[arn] = true
		if !first {
			found = &t
			l.env.Log("warn", fmt.Sprintf("A task crashed (%d; %d fail the step): %s", len(*seen), stoppedTaskLimit, describeStop(t)))
		}
	}
	return found
}

// readHealth reads everything CheckHealth judges. The first successful read
// records the tasks that had already stopped, so only later stops count.
func (l *leg) readHealth(baseline map[string]bool, baselined *bool) (Health, error) {
	svc, err := l.describe(false)
	if err != nil {
		return Health{}, err
	}
	h := Health{Service: svc}
	if svc.DesiredCount == 0 {
		return h, nil
	}
	stopped, _, cause := l.stoppedTasks("", time.Time{})
	if cause != nil {
		return Health{}, cause // the original error, so its code and status are kept
	}
	h.Stopped = stopped
	for _, t := range stopped {
		arn := aws.ToString(t.TaskArn)
		if *baselined && !baseline[arn] {
			h.NewStops = append(h.NewStops, t)
		}
		baseline[arn] = true
	}
	*baselined = true

	seen := map[string]bool{}
	for _, lb := range svc.LoadBalancers {
		arn := aws.ToString(lb.TargetGroupArn)
		if arn == "" || seen[arn] {
			continue
		}
		seen[arn] = true
		callCtx, cancel := l.callContext()
		out, err := l.cl.ELB.DescribeTargetHealth(callCtx, &elb.DescribeTargetHealthInput{TargetGroupArn: aws.String(arn)})
		cancel()
		if err != nil {
			return Health{}, err
		}
		group := TargetGroup{ARN: arn}
		for _, d := range out.TargetHealthDescriptions {
			state := elbtypes.TargetHealthStateEnumUnused
			if d.TargetHealth != nil {
				state = d.TargetHealth.State
			}
			group.States = append(group.States, state)
		}
		h.Targets = append(h.Targets, group)
	}
	return h, nil
}
