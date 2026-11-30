package ecsservice

import (
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// unconfirmed records what kept the stable window from completing since the
// rollout last looked complete.
type unconfirmed struct {
	service string // the last failed service read
	tasks   string // the last failed stopped-task read
	crashes int    // the tracked deployment's stopped tasks when one last restarted the window
}

// waitRollout judges the tracked deployment until the rollout is complete and
// has stayed so for the stable window, or fails, or cannot be known. since is
// the earliest stop time of a task that counts against the deployment.
func (l *leg) waitRollout(target Target, since time.Time) queue.Outcome {
	clock := l.x.d.Clock
	start := clock.Now()
	var failingSince time.Time
	failing := false
	var stableSince time.Time
	stableCrashes, stableLogged, lookedComplete := 0, false, false
	var why unconfirmed

	for {
		if l.ctx.Err() != nil {
			return l.interrupted()
		}
		l.noteCancel()

		obs := Observation{Elapsed: clock.Now().Sub(start)}
		svc, err := l.describe(false)
		switch {
		case err != nil && l.ctx.Err() != nil:
			return l.interrupted()
		case err != nil:
			stableSince = time.Time{} // a round that saw nothing cannot count towards stability
			if !failing {
				failing, failingSince = true, clock.Now()
				l.env.Log("warn", fmt.Sprintf("The service could not be read (%s); trying again.", codeOf(err)))
			}
			obs.ReadFailures = clock.Now().Sub(failingSince)
			if obs.ReadFailures >= ReadFailureLimit {
				l.env.Log("error", "The service could not be read for "+ReadFailureLimit.String()+"; the outcome is not known.")
				return l.end("unknown", "could not read the service for "+ReadFailureLimit.String(), resolve.ErrorDetail("ecs:DescribeServices", err))
			}
			if lookedComplete {
				why.service = resolve.ErrorDetail("ecs:DescribeServices", err)
				if obs.Elapsed > l.timeout {
					return l.unconfirmedAtTimeout(why)
				}
			}
		default:
			failing = false
			obs.Service = svc
			ours, _ := find(svc, target)
			var id string
			if ours != nil {
				id = aws.ToString(ours.Id)
			}
			var tasksUnread string
			if id != "" {
				obs.StoppedTasks, tasksUnread, _ = l.stoppedTasks(id, since)
			}
			v := JudgeRollout(obs, target, l.timeout)
			windowed := v.State == "succeeded"
			if windowed && tasksUnread != "" {
				stableSince = time.Time{}
				why.tasks = tasksUnread
				v = Verdict{State: "waiting"}
			} else if windowed {
				// A rollout can look steady for a moment between crashes: the
				// verdict must hold for StableFor with no new stopped task.
				now, crashes := clock.Now(), len(unreplacedStops(obs.StoppedTasks, id))
				if stableSince.IsZero() || crashes > stableCrashes {
					if !stableSince.IsZero() {
						why.crashes = crashes
					}
					stableSince, stableCrashes = now, crashes
					if !stableLogged {
						stableLogged = true
						l.env.Log("info", "rollout looks complete; confirming it stays stable for "+l.x.d.StableFor.String())
					}
				}
				if now.Sub(stableSince) < l.x.d.StableFor {
					v = Verdict{State: "waiting"}
				}
			} else if v.State == "waiting" {
				stableSince = time.Time{}
			}
			lookedComplete = windowed
			if !windowed {
				why = unconfirmed{}
			} else if v.State == "waiting" && obs.Elapsed > l.timeout {
				return l.unconfirmedAtTimeout(why)
			}
			if v.State != "waiting" {
				return l.finishRollout(v, svc)
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return l.interrupted()
		}
	}
}

// unconfirmedAtTimeout ends a leg whose rollout looked complete when the timeout
// passed but was never confirmed stable: unknown, not failed, because three
// stopped tasks would already have failed it.
func (l *leg) unconfirmedAtTimeout(why unconfirmed) queue.Outcome {
	var parts []string
	if why.tasks != "" {
		parts = append(parts, "the stopped tasks could not be read ("+why.tasks+")")
	}
	if why.service != "" {
		parts = append(parts, "the service could not be read ("+why.service+")")
	}
	if why.crashes > 0 {
		parts = append(parts, fmt.Sprintf("tasks kept stopping (%d stopped)", why.crashes))
	}
	if len(parts) == 0 {
		parts = append(parts, "the stable window did not complete")
	}
	short := "rollout looked complete but could not be confirmed stable within " + l.timeout.String()
	l.env.Log("error", short)
	return l.end("unknown", short, strings.Join(parts, "; "))
}

// finishRollout logs and returns the outcome for a verdict that ends the wait.
func (l *leg) finishRollout(v Verdict, svc ecstypes.Service) queue.Outcome {
	switch v.State {
	case "succeeded":
		l.env.Log("ok", fmt.Sprintf("%s runs %d of %d tasks", l.ref.Service, svc.RunningCount, svc.DesiredCount))
		return l.end("succeeded", "", "")
	case "failed":
		l.env.Log("error", v.Short+": "+v.Detail)
		return l.end("failed", v.Short, v.Detail)
	default:
		l.env.Log("error", v.Short)
		return l.end("unknown", v.Short, v.Detail)
	}
}
