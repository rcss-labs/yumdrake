package ecrpromote

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrscan"
	"github.com/rcss-labs/yumdrake/internal/ecrsigning"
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
	// shownFindings is how many findings a log line list, a failure and an approval summary name.
	shownFindings = 10
	// maxResultFindings is how many findings the leg's result keeps.
	maxResultFindings = 20
)

// checkpoint is what the gates keep for a later attempt of the leg.
type checkpoint struct {
	GateDigest    string    `json:"gate_digest,omitempty"`
	GatePassedAt  time.Time `json:"gate_passed_at"`
	WaitStartedAt time.Time `json:"wait_started_at"`
	ApprovedBy    []string  `json:"approved_by,omitempty"`

	// ApprovalOpenedFor is the digest whose scan approval an attempt may have
	// opened, so that a later attempt that no longer needs it can withdraw it.
	ApprovalOpenedFor string `json:"approval_opened_for,omitempty"`

	SigningDigest        string    `json:"signing_digest,omitempty"`
	SigningPassed        bool      `json:"signing_passed,omitempty"`
	SigningPassedAt      time.Time `json:"signing_passed_at"`
	SigningWaitStartedAt time.Time `json:"signing_wait_started_at"`
}

// gateResult is what the gates leave for the copy and the result.
type gateResult struct {
	scan       *manifest.ScanPlan
	signing    *manifest.SigningPlan
	approvedBy []string
	// passedAt is when the last gate passed (zero without gates): the copy's
	// time limit counts from it.
	passedAt time.Time
}

// gates runs signed_by and the scan gate, in that order, before anything is
// written.
type gates struct {
	x      *executor
	env    runner.Env
	task   queue.Claimed
	plan   manifest.StepPlan
	source ecrimage.Repository
	from   ecrimage.API
	cfg    aws.Config
	cp     checkpoint
}

func (g *gates) save(ctx context.Context) {
	if err := g.env.Checkpoint(ctx, g.cp); err != nil {
		g.env.Log("warn", "The progress of the gate could not be saved; a later attempt may wait again.")
	}
}

// interrupted ends the leg when the attempt is ending (lease lost, shutdown):
// nothing is decided and the next attempt carries on.
func (g *gates) interrupted(what string) *queue.Outcome {
	g.env.Log("warn", "Stopped while waiting for "+what+".")
	o := end("unknown", "stopped while waiting for "+what, "")
	return &o
}

func (g *gates) cancelled(what string) *queue.Outcome {
	g.env.Log("warn", "Cancelled while waiting for "+what+".")
	o := end("cancelled", "cancelled while waiting for "+what, "")
	return &o
}

func (g *gates) fail(short, detail string) *queue.Outcome {
	g.env.Log("error", short+".")
	o := end("failed", short, detail)
	return &o
}

func (g *gates) awsFailure(ctx context.Context, operation, short string, err error) *queue.Outcome {
	g.env.Log("error", short+" ("+resolve.ErrorCode(err)+").")
	state := "failed"
	if ctx.Err() != nil {
		state = "unknown"
	}
	o := end(state, short, resolve.ErrorDetail(operation, err))
	return &o
}

func (g *gates) run(ctx context.Context) (gateResult, *queue.Outcome) {
	var result gateResult
	digest := g.plan.Digest
	if g.plan.Signing != nil {
		signing, out := g.checkSigning(ctx)
		if out != nil {
			return result, out
		}
		result.signing = signing
		result.passedAt = g.cp.SigningPassedAt
	}
	if g.plan.Scan == nil {
		return result, nil
	}
	if g.cp.GateDigest == digest && !g.cp.GatePassedAt.IsZero() {
		g.env.Log("info", "The scan gate passed on an earlier attempt.")
		result.approvedBy = g.cp.ApprovedBy
		if g.cp.GatePassedAt.After(result.passedAt) {
			result.passedAt = g.cp.GatePassedAt
		}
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
	result.scan = &shown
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
		result.approvedBy = names
	default:
		g.env.Log("info", "Scan gate passed: "+judged.Reason+".")
	}
	g.cp.GateDigest, g.cp.GatePassedAt = digest, g.x.d.Clock.Now()
	result.passedAt = g.cp.GatePassedAt
	g.save(ctx)
	return result, nil
}

// judge reads the scan of the image and judges it, waiting for a scan that
// has not finished.
func (g *gates) judge(ctx context.Context, image ecrimage.Image) (manifest.ScanPlan, *queue.Outcome) {
	gate := g.plan.Scan.Gate
	wait := gate.Wait
	if wait <= 0 {
		wait = spec.DefaultScanWait
	}
	api := g.x.d.Scan(g.cfg)
	// failed holds the error of the source that failed, unwrapped, so the
	// outcome keeps its code and text.
	var failed struct {
		source string
		err    error
	}
	readers := scangate.Readers{ECR: func(ctx context.Context, image ecrimage.Image) (manifest.ScanPlan, error) {
		seen, err := ecrscan.ReadImage(ctx, api, g.source, image)
		if err != nil {
			failed.source, failed.err = manifest.ScanSourceECR, err
		}
		return seen, err
	}}
	if slicesContain(gate.SourcesOrDefault(), manifest.ScanSourceSnyk) {
		if g.x.d.Snyk == nil {
			return manifest.ScanPlan{}, g.fail(noSnykConnection, "")
		}
		snykAPI, err := g.x.d.Snyk(ctx)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return manifest.ScanPlan{}, g.fail(noSnykConnection, err.Error())
			}
			return manifest.ScanPlan{}, g.fail("could not load the Snyk connection", err.Error())
		}
		readers.Snyk = func(ctx context.Context, image ecrimage.Image) (manifest.ScanPlan, error) {
			seen, err := snykscan.Read(ctx, snykAPI, image)
			if err != nil {
				failed.source, failed.err = manifest.ScanSourceSnyk, err
			}
			return seen, err
		}
	}
	announced := false
	for {
		seen, err := scangate.Read(ctx, gate, readers, image)
		if err != nil {
			return seen, g.readFailure(ctx, failed.source, failed.err, err)
		}
		judged := ecrscan.Judge(gate, seen)
		if judged.Verdict != manifest.ScanWait {
			return judged, nil
		}
		if g.cp.WaitStartedAt.IsZero() {
			g.cp.WaitStartedAt = g.x.d.Clock.Now()
			g.save(ctx)
		}
		if !g.x.d.Clock.Now().Before(g.cp.WaitStartedAt.Add(wait)) {
			seen.Status, seen.Reason = manifest.ScanUnscanned, fmt.Sprintf("the scan did not finish within %s", wait)
			return ecrscan.Judge(gate, seen), nil
		}
		if g.env.CancelRequested(ctx) {
			return seen, g.cancelled("the scan")
		}
		if !announced {
			g.env.Log("info", fmt.Sprintf("The scan has not finished; waiting up to %s for it.", wait))
			announced = true
		}
		if err := g.x.d.Clock.Sleep(ctx, g.x.d.ScanPoll); err != nil {
			return seen, g.interrupted("the scan")
		}
	}
}

// noSnykConnection is why a gate that names snyk fails on a runner without one.
const noSnykConnection = "the scan names snyk, but this runner has no Snyk connection"

func slicesContain(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// readFailure ends the leg for a source that could not be read: source and
// cause say which one and why (empty when scangate itself refused).
func (g *gates) readFailure(ctx context.Context, source string, cause, wrapped error) *queue.Outcome {
	switch source {
	case manifest.ScanSourceECR:
		return g.awsFailure(ctx, "ecr:DescribeImageScanFindings", "could not read the scan findings of "+g.source.Name, cause)
	case manifest.ScanSourceSnyk:
		if ctx.Err() != nil {
			return g.interrupted("Snyk")
		}
		if status := snyk.StatusOf(cause); status == http.StatusUnauthorized || status == http.StatusForbidden {
			return g.fail("Snyk refused the runner's token: check the connection in Admin, Snyk", cause.Error())
		}
		return g.fail("could not read the scan findings of "+g.source.Name+" from Snyk", cause.Error())
	}
	return g.fail("could not read the scan findings of "+g.source.Name, wrapped.Error())
}

func (g *gates) logFindings(judged manifest.ScanPlan) {
	g.env.Log("info", "Scan: "+judged.Reason+".")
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

// approve asks the gate's approvers and waits for their decision. It returns
// who approved, or the outcome that ends the leg.
func (g *gates) approve(ctx context.Context, judged manifest.ScanPlan) ([]string, *queue.Outcome) {
	waiter := g.x.d.Approvals
	if waiter == nil {
		return nil, g.fail("the scan gate needs an approval, and this runner cannot ask for one", "")
	}
	request := g.approvalRequest(judged)
	leg := approval.Leg{RunID: g.task.Leg.RunID, LegID: g.task.Leg.ID}
	g.env.Log("info", "Asking for an approval before the copy.")
	// Recorded before Open: an attempt that dies in between may have opened it.
	g.cp.ApprovalOpenedFor = g.plan.Digest
	g.save(ctx)
	decision, err := openAndWait(ctx, waiter, leg, request)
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

// approvalRequest is what the scan gate asks its approvers.
func (g *gates) approvalRequest(judged manifest.ScanPlan) approval.Request {
	gate := g.plan.Scan.Gate
	var from spec.Approvers
	if gate.Approve != nil {
		from = spec.Approvers{Groups: gate.Approve.Groups, Users: gate.Approve.Users}
	}
	summary := judged.Reason
	if lines := findingLines(judged.Findings); lines != "" {
		summary += "\n" + lines
	}
	return approval.Request{
		Key: "scan:" + g.plan.Digest, From: from, Required: gate.Required,
		Title:   "Promote " + g.source.Name + "@" + shortDigest(g.plan.Digest) + " despite its scan findings",
		Summary: summary,
	}
}

// withdrawStaleApproval ends the request an earlier attempt may have opened
// when the scan no longer needs an approval (it was scanned again, or the
// findings are gone), so that nobody is asked about it any more.
func (g *gates) withdrawStaleApproval(ctx context.Context) {
	waiter := g.x.d.Approvals
	if g.cp.ApprovalOpenedFor != g.plan.Digest || waiter == nil {
		return
	}
	request := g.approvalRequest(manifest.ScanPlan{})
	leg := approval.Leg{RunID: g.task.Leg.RunID, LegID: g.task.Leg.ID}
	pending, err := waiter.Open(ctx, leg, request)
	if err == nil {
		err = waiter.Withdraw(ctx, pending, "the scan no longer needs an approval")
	}
	if err != nil {
		g.env.Log("warn", "The approval an earlier attempt asked for could not be withdrawn.")
		return
	}
	g.env.Log("info", "The scan no longer needs an approval; the request an earlier attempt opened was withdrawn.")
	g.cp.ApprovalOpenedFor = ""
	g.save(ctx)
}

// openAndWait is the only place the approval Waiter is used.
func openAndWait(ctx context.Context, w approval.Waiter, leg approval.Leg, request approval.Request) (approval.Decision, error) {
	pending, err := w.Open(ctx, leg, request)
	if err != nil {
		return approval.Decision{}, err
	}
	return w.Wait(ctx, pending)
}

// checkSigning requires ECR's signing record of the source digest for the
// step's profile, waiting for one that is still in progress.
func (g *gates) checkSigning(ctx context.Context) (*manifest.SigningPlan, *queue.Outcome) {
	want := g.plan.Signing
	digest := g.plan.Digest
	if g.cp.SigningDigest == digest && g.cp.SigningPassed {
		g.env.Log("info", "The signing check passed on an earlier attempt.")
		done := *want
		done.Status, done.Reason = manifest.SigningComplete, "COMPLETE"
		return &done, nil
	}
	wait := want.Wait
	if wait <= 0 {
		wait = spec.DefaultSigningWait
	}
	api := g.x.d.Signing(g.cfg)
	announced := false
	for {
		seen, err := ecrsigning.Read(ctx, api, g.source, digest, want.Profile)
		if err != nil {
			return nil, g.awsFailure(ctx, "ecr:DescribeImageSigningStatus", "could not read the signing status of "+g.source.Name, err)
		}
		seen.Wait = want.Wait
		if seen.Status == manifest.SigningPending {
			if g.cp.SigningWaitStartedAt.IsZero() {
				g.cp.SigningWaitStartedAt = g.x.d.Clock.Now()
				g.save(ctx)
			}
			if !g.x.d.Clock.Now().Before(g.cp.SigningWaitStartedAt.Add(wait)) {
				seen.Status, seen.Reason = manifest.SigningMissing, fmt.Sprintf("ECR's signing did not finish within %s", wait)
			} else {
				if g.env.CancelRequested(ctx) {
					return &seen, g.cancelled("the signing")
				}
				if !announced {
					g.env.Log("info", fmt.Sprintf("ECR is still signing the image; waiting up to %s for it.", wait))
					announced = true
				}
				if err := g.x.d.Clock.Sleep(ctx, g.x.d.ScanPoll); err != nil {
					return &seen, g.interrupted("the signing")
				}
				continue
			}
		}
		if seen.Status != manifest.SigningComplete {
			return &seen, g.fail("signed_by: "+seen.Reason, "")
		}
		g.env.Log("info", "The image is signed with "+want.Profile+" (ECR's signing record is COMPLETE).")
		g.cp.SigningDigest, g.cp.SigningPassed, g.cp.SigningPassedAt = digest, true, g.x.d.Clock.Now()
		g.save(ctx)
		return &seen, nil
	}
}
