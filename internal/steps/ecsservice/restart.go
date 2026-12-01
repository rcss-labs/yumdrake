package ecsservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// restartState is the leg's checkpoint: the deployment it created or adopted.
type restartState struct {
	DeploymentID string    `json:"deployment_id"`
	CreatedAt    time.Time `json:"created_at"`
	Adopted      bool      `json:"adopted,omitempty"`
}

// restart forces a new deployment of the service's current task definition and
// waits for that deployment, by id, to complete. The old deployment shares the
// task definition, so the task definition cannot tell them apart.
func (l *leg) restart() queue.Outcome {
	var st restartState
	found, err := l.env.Resume(&st)
	if err != nil {
		l.env.Log("error", "The leg's saved progress could not be read.")
		return l.end("unknown", "could not read the leg's saved progress", resolve.ErrorDetail("reading progress", err))
	}
	if !found || st.DeploymentID == "" {
		svc, err := l.describe(false)
		if err != nil {
			return *l.readFailed("restart", "ecs:DescribeServices", err)
		}
		if status := aws.ToString(svc.Status); status != "ACTIVE" {
			l.env.Log("error", "The service is "+status+", not ACTIVE.")
			return l.end("failed", "the service is not active", "its status is "+status)
		}
		if svc.DesiredCount == 0 && !l.hasOp(opForceNewDeployment) {
			l.env.Log("ok", "The service's desired count is 0, nothing to restart.")
			return l.end("succeeded", "", "")
		}
		var out *queue.Outcome
		if st, out = l.forceDeployment(primaryDeploymentID(svc)); out != nil {
			return *out
		}
		if out := l.checkpoint(st); out != nil {
			return *out
		}
	}
	l.res = Result{DeploymentID: st.DeploymentID, Adopted: st.Adopted}
	return l.waitRollout(Target{DeploymentID: st.DeploymentID, CreatedAt: st.CreatedAt}, time.Time{})
}

// forceDeployment makes the one change of the step and returns the deployment
// it created. After an interrupted attempt it adopts the deployment created at
// or after the intended time (less clock skew) instead of forcing a second one.
func (l *leg) forceDeployment(previousPrimary string) (restartState, *queue.Outcome) {
	key := opForceNewDeployment + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	intent := map[string]string{"cluster": l.ref.Cluster, "service": l.ref.Service, "previous_deployment": previousPrimary}
	start := l.x.d.Clock.Now()

	var created restartState
	call := func(ctx context.Context) (any, error) {
		out, err := l.cl.ECS.UpdateService(ctx, &ecs.UpdateServiceInput{
			Cluster: aws.String(l.ref.Cluster), Service: aws.String(l.ref.Service), ForceNewDeployment: true,
		})
		if err != nil {
			return nil, err
		}
		if out.Service != nil {
			created = newestDeployment(out.Service.Deployments)
		}
		return created, nil
	}

	a := l.once(opForceNewDeployment, key, intent, call)
	if errors.Is(a.err, runner.ErrAmbiguous) {
		intended := l.opTime(opForceNewDeployment)
		adopted, ok, err := l.deploymentSince(intended, l.previousDeployment())
		if err != nil {
			l.env.Log("error", fmt.Sprintf("An interrupted restart could not be checked (%s).", codeOf(err)))
			return restartState{}, l.stopped("unknown", "could not check an interrupted restart", resolve.ErrorDetail("ecs:DescribeServices", err))
		}
		delete(l.pending, opForceNewDeployment)
		if ok {
			adopted.Adopted = true
			l.env.Log("info", fmt.Sprintf("adopting deployment %s, created by an earlier attempt", adopted.DeploymentID))
			return adopted, nil
		}
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancelled before the service was restarted.")
			return restartState{}, l.stopped("failed", "cancelled before the service was restarted", "No deployment was created for this leg.")
		}
		a = l.once(opForceNewDeployment, fmt.Sprintf("%s:retry-%d", key, l.task.Leg.Attempt), intent, call)
	}
	if out := l.refused(a, "restart", "ecs:UpdateService"); out != nil {
		return restartState{}, out
	}
	if !a.fnRan {
		// Done by an earlier attempt that did not get to checkpoint: the record holds the deployment.
		_ = json.Unmarshal(a.op.Result, &created)
	}
	if created.DeploymentID == "" {
		// The answer did not name the deployment: find the one created since the call.
		found, ok, err := l.deploymentSince(start, previousPrimary)
		if err != nil || !ok {
			l.env.Log("error", "The new deployment could not be identified.")
			return restartState{}, l.stopped("unknown", "could not identify the new deployment", "")
		}
		created = found
	}
	l.env.Log("info", fmt.Sprintf("Started deployment %s of %s.", created.DeploymentID, l.ref.Service))
	return created, nil
}

// previousDeployment is the id of the PRIMARY deployment the first attempt saw
// before it asked for a new one, from that attempt's recorded intent; empty when
// the intent does not carry it.
func (l *leg) previousDeployment() string {
	for _, op := range l.ops {
		if op.Name != opForceNewDeployment {
			continue
		}
		var intent struct {
			Previous string `json:"previous_deployment"`
		}
		_ = json.Unmarshal(op.Intent, &intent)
		return intent.Previous
	}
	return ""
}

// primaryDeploymentID is the id of the service's PRIMARY deployment, "" if none.
func primaryDeploymentID(svc ecstypes.Service) string {
	for _, d := range svc.Deployments {
		if aws.ToString(d.Status) == "PRIMARY" {
			return aws.ToString(d.Id)
		}
	}
	return ""
}

// deploymentSince returns the newest deployment created at or after t less the
// clock skew between the database and ECS. The deployment named exclude (the one
// that existed before the change was asked for) is never returned: this leg did
// not create it.
func (l *leg) deploymentSince(t time.Time, exclude string) (restartState, bool, error) {
	svc, err := l.describe(false)
	if err != nil {
		return restartState{}, false, err
	}
	var best ecstypes.Deployment
	for _, d := range svc.Deployments {
		if d.CreatedAt == nil || (exclude != "" && aws.ToString(d.Id) == exclude) || (!t.IsZero() && d.CreatedAt.Before(t.Add(-clockSkew))) {
			continue
		}
		if best.CreatedAt == nil || d.CreatedAt.After(*best.CreatedAt) {
			best = d
		}
	}
	if best.CreatedAt == nil {
		return restartState{}, false, nil
	}
	return restartState{DeploymentID: aws.ToString(best.Id), CreatedAt: *best.CreatedAt}, true, nil
}

// newestDeployment is the PRIMARY deployment of an UpdateService answer, else
// the newest one.
func newestDeployment(ds []ecstypes.Deployment) restartState {
	var best *ecstypes.Deployment
	for i := range ds {
		d := &ds[i]
		switch {
		case aws.ToString(d.Status) == "PRIMARY":
			best = d
		case best == nil || (aws.ToString(best.Status) != "PRIMARY" && d.CreatedAt != nil && (best.CreatedAt == nil || d.CreatedAt.After(*best.CreatedAt))):
			best = d
		}
		if aws.ToString(d.Status) == "PRIMARY" {
			break
		}
	}
	if best == nil {
		return restartState{}
	}
	st := restartState{DeploymentID: aws.ToString(best.Id)}
	if best.CreatedAt != nil {
		st.CreatedAt = *best.CreatedAt
	}
	return st
}
