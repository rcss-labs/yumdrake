// Package snykcheck is the "snyk-check" step: it reads what Snyk Container
// says about an ECR image, pinned by digest at planning, judges it with the
// step's gate (fail_on, approve_on, approve, wait, allow_unscanned) and ends
// the leg failed or succeeded. It copies and changes nothing.
//
// IAM actions: ecr:BatchGetImage on the repository. Snyk is read with the
// admin's Snyk connection. Failure text never carries a token.
package snykcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrscan"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/scangate"
	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/snykscan"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	// shownFindings is how many findings a log list, a failure and an approval summary name.
	shownFindings = 10
	// maxResultFindings is how many findings the leg's result keeps.
	maxResultFindings = 20

	noConnection = "the scan names snyk, but this runner has no Snyk connection"
)

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an account.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// ECR builds the ECR client; nil means the SDK client, pointed at Options'
	// endpoint when it names one.
	ECR     func(cfg aws.Config) ecrimage.API
	Options awsx.Options
	// Snyk returns the client of the Snyk connection; nil, or an error, fails the leg.
	Snyk func(ctx context.Context) (snyk.API, error)
	// Approvals asks for the approval a gate needs; nil means none can be
	// asked, so such a gate fails the leg.
	Approvals approval.Waiter
	// Clock lets tests run the waits without real time; nil means real time.
	Clock Clock
	// Poll is the wait between reads of a scan that has not finished; default 30s.
	Poll time.Duration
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

// Result is the leg's result.
type Result struct {
	Digest string `json:"digest"`
	// Scan is what the gate saw and decided (findings cut to 20); nil when an
	// earlier attempt had already passed the gate.
	Scan *manifest.ScanPlan `json:"scan,omitempty"`
	// ApprovedBy names the people who approved the gate's request.
	ApprovedBy []string `json:"approved_by,omitempty"`
}

// checkpoint is what a later attempt of the leg needs.
type checkpoint struct {
	GateDigest    string    `json:"gate_digest,omitempty"`
	GatePassedAt  time.Time `json:"gate_passed_at"`
	WaitStartedAt time.Time `json:"wait_started_at"`
	ApprovedBy    []string  `json:"approved_by,omitempty"`
	// ApprovalOpenedFor is the digest whose approval an attempt may have
	// opened, so a later attempt that no longer needs it can withdraw it.
	ApprovalOpenedFor string `json:"approval_opened_for,omitempty"`
}

type executor struct{ d Deps }

// New returns the "snyk-check" executor.
func New(d Deps) runner.Executor {
	if d.ECR == nil {
		options := d.Options
		d.ECR = func(cfg aws.Config) ecrimage.API {
			return ecr.NewFromConfig(cfg, func(o *ecr.Options) {
				if options.EndpointURL != "" {
					o.BaseEndpoint = aws.String(options.EndpointURL)
				}
			})
		}
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	if d.Poll <= 0 {
		d.Poll = 30 * time.Second
	}
	return &executor{d: d}
}

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	plan, out := planOf(env, task)
	if out != nil {
		return *out
	}
	if plan.SnykCheck == nil || plan.Digest == "" || plan.Scan == nil {
		env.Log("error", "The plan's image or gate is not usable.")
		return end("failed", "the plan's image or gate is not usable", "")
	}
	source := ecrimage.Repository{Account: plan.SnykCheck.Account, Name: plan.SnykCheck.Repository}
	session := sessionPrefix + strconv.FormatInt(task.Run.ID, 10)
	cfg, err := x.d.AWS(ctx, plan.SnykCheck.Account, plan.SnykCheck.Region, session)
	if err != nil {
		env.Log("error", "Could not get credentials for account "+plan.SnykCheck.Account+".")
		return end("failed", "could not get credentials for account "+plan.SnykCheck.Account, resolve.ErrorDetail("sign-in", err))
	}
	g := &gate{x: x, env: env, task: task, plan: plan, source: source, from: x.d.ECR(cfg)}
	if found, err := env.Resume(&g.cp); err != nil || !found {
		g.cp = checkpoint{}
	}
	result, out := g.run(ctx)
	if out != nil {
		return *out
	}
	verdict := "pass"
	if len(result.ApprovedBy) > 0 {
		verdict = "approved"
	}
	raw, _ := json.Marshal(result) // plain fields cannot fail to encode
	return queue.Outcome{State: "succeeded", Result: raw, Outputs: map[string]string{"digest": plan.Digest, "verdict": verdict}}
}

// planOf finds this leg's step plan in the run's manifest.
func planOf(env runner.Env, task queue.Claimed) (manifest.StepPlan, *queue.Outcome) {
	fail := func(short, detail string) (manifest.StepPlan, *queue.Outcome) {
		out := end("failed", short, detail)
		return manifest.StepPlan{}, &out
	}
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		env.Log("error", "The run's manifest could not be read.")
		return fail("the run's manifest could not be read", "")
	}
	for _, service := range m.Services {
		if service.Name != task.Leg.Service {
			continue
		}
		for _, plan := range service.Steps {
			if task.Step == nil || plan.Name != task.Step.Name {
				continue
			}
			if plan.Unreadable {
				env.Log("error", "The plan could not read what this step works on.")
				return fail("the plan could not read what this step works on", "see the plan's failed checks")
			}
			return plan, nil
		}
	}
	env.Log("error", "The run's plan has nothing for this step and service.")
	return fail("the run's plan has no plan for this step and service", "")
}

func shortDigest(digest string) string {
	if len(digest) > 19 {
		return digest[:19]
	}
	return digest
}

// gate is one run of the gate loop.
type gate struct {
	x      *executor
	env    runner.Env
	task   queue.Claimed
	plan   manifest.StepPlan
	source ecrimage.Repository
	from   ecrimage.API
	cp     checkpoint
}

func (g *gate) save(ctx context.Context) {
	if err := g.env.Checkpoint(ctx, g.cp); err != nil {
		g.env.Log("warn", "The progress of the gate could not be saved; a later attempt may wait again.")
	}
}

func (g *gate) interrupted(what string) *queue.Outcome {
	g.env.Log("warn", "Stopped while waiting for "+what+".")
	o := end("unknown", "stopped while waiting for "+what, "")
	return &o
}

func (g *gate) cancelled(what string) *queue.Outcome {
	g.env.Log("warn", "Cancelled while waiting for "+what+".")
	o := end("cancelled", "cancelled while waiting for "+what, "")
	return &o
}

func (g *gate) fail(short, detail string) *queue.Outcome {
	g.env.Log("error", short+".")
	o := end("failed", short, detail)
	return &o
}

func (g *gate) awsFailure(ctx context.Context, operation, short string, err error) *queue.Outcome {
	g.env.Log("error", short+" ("+resolve.ErrorCode(err)+").")
	state := "failed"
	if ctx.Err() != nil {
		state = "unknown"
	}
	o := end(state, short, resolve.ErrorDetail(operation, err))
	return &o
}

func (g *gate) run(ctx context.Context) (Result, *queue.Outcome) {
	digest := g.plan.Digest
	result := Result{Digest: digest}
	if g.cp.GateDigest == digest && !g.cp.GatePassedAt.IsZero() {
		g.env.Log("info", "The Snyk gate passed on an earlier attempt.")
		result.ApprovedBy = g.cp.ApprovedBy
		return result, nil
	}
	image, err := ecrimage.Load(ctx, g.from, g.source, digest)
	if err != nil {
		if errors.Is(err, ecrimage.ErrImageNotFound) {
			return result, g.fail("image "+shortDigest(digest)+" changed since planning: it is no longer in repository "+g.source.Name, "")
		}
		return result, g.awsFailure(ctx, "ecr:BatchGetImage", "could not read the image from "+g.source.Name, err)
	}
	judged, out := g.judge(ctx, image)
	if out != nil {
		return result, out
	}
	if judged.Verdict != manifest.ScanApprove {
		g.withdrawStaleApproval(ctx)
	}
	shown := judged
	if len(shown.Findings) > maxResultFindings {
		shown.Truncated += len(shown.Findings) - maxResultFindings
		shown.Findings = shown.Findings[:maxResultFindings]
	}
	result.Scan = &shown
	switch judged.Verdict {
	case manifest.ScanFail:
		g.logFindings(judged)
		return result, g.fail("scan gate: "+judged.Reason, findingLines(judged.Findings))
	case manifest.ScanApprove:
		g.logFindings(judged)
		names, out := g.approve(ctx, judged)
		if out != nil {
			return result, out
		}
		g.cp.ApprovedBy = names
		result.ApprovedBy = names
	default:
		g.env.Log("info", "Snyk gate passed: "+judged.Reason+".")
	}
	g.cp.GateDigest, g.cp.GatePassedAt = digest, g.x.d.Clock.Now()
	g.save(ctx)
	return result, nil
}

// judge reads Snyk's findings of the image and judges them, waiting for an
// image Snyk has not tested yet.
func (g *gate) judge(ctx context.Context, image ecrimage.Image) (manifest.ScanPlan, *queue.Outcome) {
	scan := g.plan.Scan.Gate
	scan.Sources = []string{manifest.ScanSourceSnyk} // this step reads Snyk and nothing else
	wait := scan.Wait
	if wait <= 0 {
		wait = spec.DefaultScanWait
	}
	if g.x.d.Snyk == nil {
		return manifest.ScanPlan{}, g.fail(noConnection, "")
	}
	api, err := g.x.d.Snyk(ctx)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return manifest.ScanPlan{}, g.fail(noConnection, err.Error())
		}
		return manifest.ScanPlan{}, g.fail("could not load the Snyk connection", err.Error())
	}
	var readErr error
	readers := scangate.Readers{Snyk: func(ctx context.Context, image ecrimage.Image) (manifest.ScanPlan, error) {
		seen, err := snykscan.Read(ctx, api, image)
		readErr = err
		return seen, err
	}}
	announced := false
	for {
		seen, err := scangate.Read(ctx, scan, readers, image)
		if err != nil {
			return seen, g.readFailure(ctx, readErr, err)
		}
		judged := ecrscan.Judge(scan, seen)
		if judged.Verdict != manifest.ScanWait {
			return judged, nil
		}
		if g.cp.WaitStartedAt.IsZero() {
			g.cp.WaitStartedAt = g.x.d.Clock.Now()
			g.save(ctx)
		}
		if !g.x.d.Clock.Now().Before(g.cp.WaitStartedAt.Add(wait)) {
			seen.Status, seen.Reason = manifest.ScanUnscanned, fmt.Sprintf("the scan did not finish within %s", wait)
			return ecrscan.Judge(scan, seen), nil
		}
		if g.env.CancelRequested(ctx) {
			return seen, g.cancelled("the scan")
		}
		if !announced {
			g.env.Log("info", fmt.Sprintf("Snyk has not tested the image yet; waiting up to %s for it.", wait))
			announced = true
		}
		if err := g.x.d.Clock.Sleep(ctx, g.x.d.Poll); err != nil {
			return seen, g.interrupted("the scan")
		}
	}
}

func (g *gate) readFailure(ctx context.Context, cause, wrapped error) *queue.Outcome {
	if cause == nil {
		return g.fail("could not read the scan findings of "+g.source.Name, wrapped.Error())
	}
	if ctx.Err() != nil {
		return g.interrupted("Snyk")
	}
	if status := snyk.StatusOf(cause); status == http.StatusUnauthorized || status == http.StatusForbidden {
		return g.fail("Snyk refused the runner's token: check the connection in Admin, Snyk", cause.Error())
	}
	return g.fail("could not read the scan findings of "+g.source.Name+" from Snyk", cause.Error())
}

func (g *gate) logFindings(judged manifest.ScanPlan) {
	g.env.Log("info", "Snyk: "+judged.Reason+".")
	for _, line := range strings.Split(findingLines(judged.Findings), "\n") {
		if line != "" {
			g.env.Log("info", line)
		}
	}
}

// findingLines is up to shownFindings findings, one per line.
func findingLines(findings []manifest.ScanFinding) string {
	var lines []string
	for i, f := range findings {
		if i == shownFindings {
			break
		}
		line := strings.Join(nonEmpty(f.CVE, f.Severity, f.Package, f.Version), " ")
		if f.FixedVersion != "" {
			line += " -> " + f.FixedVersion
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func nonEmpty(parts ...string) []string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// approve asks the gate's approvers and waits for their decision.
func (g *gate) approve(ctx context.Context, judged manifest.ScanPlan) ([]string, *queue.Outcome) {
	waiter := g.x.d.Approvals
	if waiter == nil {
		return nil, g.fail("the scan gate needs an approval, and this runner cannot ask for one", "")
	}
	request := g.approvalRequest(judged)
	leg := approval.Leg{RunID: g.task.Leg.RunID, LegID: g.task.Leg.ID}
	g.env.Log("info", "Asking for an approval.")
	// Recorded before Open: an attempt that dies in between may have opened it.
	g.cp.ApprovalOpenedFor = g.plan.Digest
	g.save(ctx)
	pending, err := waiter.Open(ctx, leg, request)
	var decision approval.Decision
	if err == nil {
		decision, err = waiter.Wait(ctx, pending)
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, g.interrupted("the approval")
		}
		return nil, g.fail("could not ask for the approval of the scan gate", err.Error())
	}
	switch decision.Outcome {
	case approval.Approved:
		g.env.Log("ok", "Approved by "+decision.DecidedBy()+".")
		names := make([]string, 0, len(decision.By))
		for _, p := range decision.By {
			names = append(names, p.Display())
		}
		return names, nil
	case approval.Rejected:
		return nil, g.fail("scan gate: rejected by "+decision.DecidedBy(), decision.Comment)
	case approval.Expired:
		return nil, g.fail("scan gate: the approval expired", "")
	case approval.Cancelled:
		g.env.Log("warn", "The approval was cancelled.")
		o := end("cancelled", "the approval of the scan gate was cancelled", decision.Comment)
		return nil, &o
	}
	return nil, g.fail(fmt.Sprintf("unexpected approval outcome %q", decision.Outcome), "")
}

func (g *gate) approvalRequest(judged manifest.ScanPlan) approval.Request {
	scan := g.plan.Scan.Gate
	var from spec.Approvers
	if scan.Approve != nil {
		from = spec.Approvers{Groups: scan.Approve.Groups, Users: scan.Approve.Users}
	}
	summary := judged.Reason
	if lines := findingLines(judged.Findings); lines != "" {
		summary += "\n" + lines
	}
	return approval.Request{
		Key: "snyk:" + g.plan.Digest, From: from, Required: scan.Required,
		Title:   "Accept " + g.source.Name + "@" + shortDigest(g.plan.Digest) + " despite its Snyk findings",
		Summary: summary,
	}
}

// withdrawStaleApproval ends the request an earlier attempt may have opened
// when the findings no longer need an approval.
func (g *gate) withdrawStaleApproval(ctx context.Context) {
	waiter := g.x.d.Approvals
	if g.cp.ApprovalOpenedFor != g.plan.Digest || waiter == nil {
		return
	}
	leg := approval.Leg{RunID: g.task.Leg.RunID, LegID: g.task.Leg.ID}
	pending, err := waiter.Open(ctx, leg, g.approvalRequest(manifest.ScanPlan{}))
	if err == nil {
		err = waiter.Withdraw(ctx, pending, "the Snyk findings no longer need an approval")
	}
	if err != nil {
		g.env.Log("warn", "The approval an earlier attempt asked for could not be withdrawn.")
		return
	}
	g.env.Log("info", "The Snyk findings no longer need an approval; the request an earlier attempt opened was withdrawn.")
	g.cp.ApprovalOpenedFor = ""
	g.save(ctx)
}
