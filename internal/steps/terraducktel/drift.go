package terraducktel

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
)

const (
	// driftShownResources is how many addresses a failure or a log line names.
	driftShownResources = 20
	// driftKeptResources is how many addresses the result keeps.
	driftKeptResources = 200
)

// NewDrift returns the "terraducktel-drift" executor. It reads the latest drift
// report of the workspace and changes nothing, so a failed read needs no
// reconciling and is simply failed.
func NewDrift(d Deps) runner.Executor {
	return &driftExecutor{d: d}
}

type driftExecutor struct{ d Deps }

func (x *driftExecutor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	plan, ok := driftPlan(task)
	if !ok {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return driftEnd("failed", "the run's plan has no usable entry for this step", "")
	}
	cl, err := x.d.Client(ctx, plan.Connection)
	if err != nil {
		env.Log("error", "There is no usable TerraDuckTel connection "+plan.Connection+"; nothing was read.")
		return driftEnd("failed", "no usable TerraDuckTel connection "+plan.Connection+": add one in Admin, TerraDuckTel", "")
	}

	report, err := cl.Drift(ctx, plan.WorkspaceID)
	if err != nil {
		short, detail := driftReadFailure(plan, err)
		env.Log("error", short)
		return driftEnd("failed", short, detail)
	}

	res := DriftResult{
		Connection:  plan.Connection,
		WorkspaceID: plan.WorkspaceID,
		Workspace:   plan.WorkspaceName,
		HasDrift:    report.HasDrift,
		DetectedAt:  report.DetectedAt,
		Modified:    report.ModifiedCount,
		Untracked:   report.UntrackedCount,
		Deleted:     report.DeletedCount,
		Mismatch:    report.MismatchCount,
	}
	for i, r := range report.Resources {
		if i == driftKeptResources {
			break
		}
		res.Resources = append(res.Resources, r.Address)
	}
	outputs := map[string]string{
		"workspace_id": plan.WorkspaceID,
		"drifted":      strconv.FormatBool(report.HasDrift),
		"detected_at":  "",
	}
	if report.DetectedAt != nil {
		outputs["detected_at"] = report.DetectedAt.UTC().Format(time.RFC3339)
	}
	resultJSON, _ := json.Marshal(res)

	if short, detail := driftPolicyFailure(plan, report, driftNow(x.d)); short != "" {
		env.Log("error", short)
		out := driftEnd("failed", short, detail)
		out.Result, out.Outputs = resultJSON, outputs
		return out
	}

	out := queue.Outcome{State: "succeeded", Result: resultJSON, Outputs: outputs}
	if report.HasDrift {
		env.Log("warn", fmt.Sprintf("The workspace has drift (%s); fail_on is not set, so the step passes.", driftCounts(report)))
	} else {
		env.Log("ok", "The workspace has no drift.")
	}
	return out
}

// driftPolicyFailure returns why the report fails the step, or "" when it passes.
func driftPolicyFailure(plan manifest.TerraDuckTelPlan, report tdt.DriftReport, now time.Time) (short, detail string) {
	if plan.MaxAge > 0 {
		if report.DetectedAt == nil {
			return "the drift report has no detected_at time, so its age cannot be checked against max_age", ""
		}
		if age := now.Sub(*report.DetectedAt); age > plan.MaxAge {
			return fmt.Sprintf("the latest drift report is %s old, max_age is %s", age.Round(time.Second), plan.MaxAge), ""
		}
	}
	if plan.FailOn == spec.TerraDuckTelFailOnDrifted && report.HasDrift {
		return "the workspace has drift (" + driftCounts(report) + ")", driftAddresses(report)
	}
	return "", ""
}

// driftReadFailure says why the report could not be read. The key never
// reaches a message: the client's errors carry none.
func driftReadFailure(plan manifest.TerraDuckTelPlan, err error) (short, detail string) {
	switch tdt.StatusOf(err) {
	case 401:
		return "the TerraDuckTel key of connection " + plan.Connection + " was refused", ""
	case 403:
		return "the key cannot see workspace " + driftWorkspaceLabel(plan), ""
	case 404:
		return "no drift report for workspace " + driftWorkspaceLabel(plan) + " yet", ""
	}
	return "the drift report of workspace " + driftWorkspaceLabel(plan) + " could not be read", err.Error()
}

func driftWorkspaceLabel(plan manifest.TerraDuckTelPlan) string {
	if plan.WorkspaceName != "" {
		return plan.WorkspaceName
	}
	return plan.WorkspaceID
}

func driftCounts(report tdt.DriftReport) string {
	return fmt.Sprintf("modified %d, untracked %d, deleted %d, mismatch %d",
		report.ModifiedCount, report.UntrackedCount, report.DeletedCount, report.MismatchCount)
}

// driftAddresses lists up to driftShownResources addresses, then how many more.
func driftAddresses(report tdt.DriftReport) string {
	var shown []string
	for i, r := range report.Resources {
		if i == driftShownResources {
			break
		}
		shown = append(shown, r.Address)
	}
	if len(shown) == 0 {
		return ""
	}
	out := "resources: " + strings.Join(shown, ", ")
	if more := len(report.Resources) - len(shown); more > 0 {
		out += fmt.Sprintf(" and %d more", more)
	}
	return out
}

// driftPlan finds the plan of this step; ok is false when there is none.
func driftPlan(task queue.Claimed) (manifest.TerraDuckTelPlan, bool) {
	if task.Step == nil {
		return manifest.TerraDuckTelPlan{}, false
	}
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		return manifest.TerraDuckTelPlan{}, false
	}
	for _, service := range m.Services {
		if service.Name != task.Leg.Service {
			continue
		}
		for _, step := range service.Steps {
			if step.Name == task.Step.Name && step.TerraDuckTel != nil {
				return *step.TerraDuckTel, true
			}
		}
	}
	return manifest.TerraDuckTelPlan{}, false
}

func driftNow(d Deps) time.Time {
	if d.Clock != nil {
		return d.Clock.Now()
	}
	return time.Now()
}

func driftEnd(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}
