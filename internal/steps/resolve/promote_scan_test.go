package resolve_test

import (
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/ecrimage/ecrfake"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

const (
	extraRegionA = "us-east-1"
	extraRegionB = "ap-south-1"
)

// regionSteps is the usual job whose promote also copies to more regions.
func regionSteps(regions ...string) []spec.Step {
	steps := promoteSteps()
	steps[0].ToRegions = regions
	return steps
}

// gateSteps is the usual job whose promote has a scan gate.
func gateSteps(gate spec.ScanGate) []spec.Step {
	steps := promoteSteps()
	steps[0].Scan = &gate
	return steps
}

func completeScan(severities ...string) *ecr.DescribeImageScanFindingsOutput {
	out := &ecr.DescribeImageScanFindingsOutput{
		ImageScanStatus:   &ecrtypes.ImageScanStatus{Status: ecrtypes.ScanStatusComplete},
		ImageScanFindings: &ecrtypes.ImageScanFindings{},
	}
	for i, severity := range severities {
		out.ImageScanFindings.Findings = append(out.ImageScanFindings.Findings, ecrtypes.ImageScanFinding{
			Name: aws.String("CVE-2026-000" + string(rune('1'+i))), Severity: ecrtypes.FindingSeverity(severity),
		})
	}
	return out
}

func scanStatus(status ecrtypes.ScanStatus) *ecr.DescribeImageScanFindingsOutput {
	return &ecr.DescribeImageScanFindingsOutput{ImageScanStatus: &ecrtypes.ImageScanStatus{Status: status, Description: aws.String("no")}}
}

func (h *promoteHarness) addRegion(region string) {
	h.world.AddRepository(account, region, apiRepoName, false)
}

func TestPromotePlanListsEveryExtraRegion(t *testing.T) {
	// The primary region listed again is not an extra one; the list comes out sorted.
	h, task := newPromoteHarness(t, regionSteps(extraRegionA, region, extraRegionB))
	h.addRegion(extraRegionA)
	h.addRegion(extraRegionB)
	// The image is already in one of them.
	for _, layer := range [][]byte{[]byte("config"), []byte("layer one"), []byte("layer two")} {
		h.world.PutLayer(account, extraRegionA, apiRepoName, layer)
	}
	raw := ecrfake.ImageManifest("application/vnd.docker.distribution.manifest.v2+json", []byte("config"), []byte("layer one"), []byte("layer two"))
	h.world.PutManifest(account, extraRegionA, apiRepoName, "application/vnd.docker.distribution.manifest.v2+json", raw, "1.4.3")
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	step := h.planStep(t, m)
	want := []manifest.PromoteRegion{
		{Region: extraRegionB, To: "111122223333.dkr.ecr.ap-south-1.amazonaws.com/api", Outcome: "copy"},
		{Region: extraRegionA, To: "111122223333.dkr.ecr.us-east-1.amazonaws.com/api", Outcome: "already there"},
	}
	if len(step.Regions) != 2 || step.Regions[0] != want[0] || step.Regions[1] != want[1] {
		t.Errorf("Regions = %+v, want %+v", step.Regions, want)
	}
	if step.Outcome != "copy" || step.Digest != h.digest {
		t.Errorf("the plan's outcome stays the primary's: %+v", step)
	}
	for _, region := range []string{extraRegionA, extraRegionB} {
		c, ok := check(m, "api", "destination ready promote "+region)
		if !ok || c.Status != "passed" || !strings.Contains(c.Detail, region) {
			t.Errorf("destination check of %s = %+v (%v)", region, c, ok)
		}
		if _, ok := check(m, "api", "destination tags promote "+region); !ok {
			t.Errorf("no mutability note for %s", region)
		}
	}
}

func TestPromotePlanFailsWhenARegionHasNoRepository(t *testing.T) {
	h, task := newPromoteHarness(t, regionSteps(extraRegionA))
	out, m := h.run(t, task)
	c, ok := check(m, "api", "destination ready promote "+extraRegionA)
	want := "repository api does not exist in account " + account + ", region " + extraRegionA + ": create it, ecr-promote does not"
	if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != want {
		t.Fatalf("State = %q, check = %+v (%v), want detail %q", out.State, c, ok, want)
	}
	if step := h.planStep(t, m); !step.Unreadable || step.Digest != "" || step.Bytes != 0 {
		t.Errorf("a failed plan pins nothing: %+v", step)
	}
}

func TestPromotePlanFailsWhenTheVersionTagIsOnAnotherImageInARegion(t *testing.T) {
	h, task := newPromoteHarness(t, regionSteps(extraRegionA))
	h.addRegion(extraRegionA)
	h.world.PushImage(account, extraRegionA, apiRepoName, []byte("other config"), [][]byte{[]byte("other layer")}, "1.4.3")
	out, m := h.run(t, task)
	c, ok := check(m, "api", "destination ready promote "+extraRegionA)
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "tag 1.4.3 in api already points at a different image") || !strings.Contains(c.Detail, extraRegionA) {
		t.Fatalf("State = %q, check = %+v (%v)", out.State, c, ok)
	}
	if primary, _ := check(m, "api", "destination ready promote"); primary.Status != "passed" {
		t.Errorf("the primary's check stays its own: %+v", primary)
	}
	if step := h.planStep(t, m); !step.Unreadable || step.Digest != "" {
		t.Errorf("a failed plan pins nothing: %+v", step)
	}
}

func TestPromotePlanSaysWhereTheExtraTagMovesInEachRegion(t *testing.T) {
	steps := regionSteps(extraRegionA, extraRegionB)
	steps[0].Tag = "stable"
	h, task := newPromoteHarness(t, steps)
	h.addRegion(extraRegionA)
	h.addRegion(extraRegionB)
	old, _ := h.world.PushImage(account, extraRegionA, apiRepoName, []byte("old config"), [][]byte{[]byte("old layer")}, "stable")
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	byRegion := map[string]manifest.PromoteRegion{}
	for _, region := range h.planStep(t, m).Regions {
		byRegion[region.Region] = region
	}
	if got := byRegion[extraRegionA]; got.TagWas != old || got.Outcome != "copy" {
		t.Errorf("%s = %+v, want the tag moving from %s", extraRegionA, got, old)
	}
	if got := byRegion[extraRegionB]; got.TagWas != "" || got.Outcome != "copy" {
		t.Errorf("%s = %+v, want the tag put", extraRegionB, got)
	}
	a, _ := check(m, "api", "destination ready promote "+extraRegionA)
	b, _ := check(m, "api", "destination ready promote "+extraRegionB)
	if !strings.Contains(a.Detail, "tag stable will move from "+old) || !strings.Contains(b.Detail, "tag stable will be put") {
		t.Errorf("details = %q / %q", a.Detail, b.Detail)
	}
}

func TestPromotePlanListsTheScanFindings(t *testing.T) {
	h, task := newPromoteHarness(t, gateSteps(spec.ScanGate{FailOn: "critical"}))
	h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, completeScan("HIGH", "LOW", "HIGH"))
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	scan := h.planStep(t, m).Scan
	if scan == nil || scan.Gate.FailOn != "critical" || scan.Gate.Wait != spec.DefaultScanWait ||
		scan.Status != manifest.ScanComplete || scan.Verdict != manifest.ScanPass ||
		scan.Counts["high"] != 2 || scan.Counts["low"] != 1 || len(scan.Findings) != 3 || scan.Findings[0].Severity != "high" {
		t.Fatalf("Scan = %+v", scan)
	}
	c, ok := check(m, "api", "scan promote")
	if !ok || c.Status != "passed" || !strings.Contains(c.Detail, "no finding at or above critical") {
		t.Errorf("scan check = %+v (%v)", c, ok)
	}
}

func TestPromotePlanFailsWhenTheScanAlreadyReachesFailOn(t *testing.T) {
	h, task := newPromoteHarness(t, gateSteps(spec.ScanGate{FailOn: "high"}))
	h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, completeScan("CRITICAL"))
	out, m := h.run(t, task)
	c, ok := check(m, "api", "scan promote")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "1 critical finding, at or above fail_on (high)") {
		t.Fatalf("State = %q, check = %+v (%v)", out.State, c, ok)
	}
	// The plan is readable: the gate refuses it, the source and destination are fine.
	step := h.planStep(t, m)
	if step.Unreadable || step.Digest != h.digest || step.Scan == nil || step.Scan.Verdict != manifest.ScanFail {
		t.Errorf("step = %+v", step)
	}
}

func TestPromotePlanSaysAnApprovalWillBeAsked(t *testing.T) {
	gate := spec.ScanGate{
		ApproveOn: "medium", Approve: &spec.Approvers{Groups: []string{"security"}, Users: []string{"lead@example.com"}}, Required: 2,
	}
	h, task := newPromoteHarness(t, gateSteps(gate))
	h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, completeScan("MEDIUM"))
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	c, ok := check(m, "api", "scan promote")
	if !ok || c.Status != "passed" || !strings.Contains(c.Detail, "before the copy") || !strings.Contains(c.Detail, "security") ||
		!strings.Contains(c.Detail, "lead@example.com") || !strings.Contains(c.Detail, "(2 approvals)") {
		t.Errorf("scan check = %+v (%v)", c, ok)
	}
	scan := h.planStep(t, m).Scan
	if scan == nil || scan.Verdict != manifest.ScanApprove || scan.Gate.Required != 2 || scan.Gate.Approve == nil ||
		len(scan.Gate.Approve.Groups) != 1 || scan.Gate.Approve.Users[0] != "lead@example.com" {
		t.Errorf("Scan = %+v", scan)
	}
}

func TestPromotePlanWaitsForAPendingScan(t *testing.T) {
	h, task := newPromoteHarness(t, gateSteps(spec.ScanGate{FailOn: "high", Wait: 3 * time.Minute}))
	// Nothing set: ECR says there is no scan yet.
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	c, ok := check(m, "api", "scan promote")
	if !ok || c.Status != "passed" || !strings.Contains(c.Detail, "has not finished") || !strings.Contains(c.Detail, h.digest) || !strings.Contains(c.Detail, "3m0s") {
		t.Errorf("scan check = %+v (%v)", c, ok)
	}
	if scan := h.planStep(t, m).Scan; scan == nil || scan.Verdict != manifest.ScanWait || scan.Status != manifest.ScanPending {
		t.Errorf("Scan = %+v", scan)
	}
}

func TestPromotePlanFailsAnUnscannedImageUnlessAllowed(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		h, task := newPromoteHarness(t, gateSteps(spec.ScanGate{FailOn: "high", AllowUnscanned: allowed}))
		h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, scanStatus(ecrtypes.ScanStatusUnsupportedImage))
		out, m := h.run(t, task)
		c, ok := check(m, "api", "scan promote")
		switch {
		case !ok:
			t.Fatalf("allowed=%v: no scan check", allowed)
		case allowed && (out.State != "succeeded" || c.Status != "passed" || !strings.Contains(c.Detail, "allowed by allow_unscanned")):
			t.Errorf("allowed: State = %q, check = %+v", out.State, c)
		case !allowed && (out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "allow_unscanned is false")):
			t.Errorf("not allowed: State = %q, check = %+v", out.State, c)
		}
	}
}

func TestPromotePlanFailsWhenTheFindingsCannotBeRead(t *testing.T) {
	h, task := newPromoteHarness(t, gateSteps(spec.ScanGate{FailOn: "high"}))
	h.world.SetScanError(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, &smithy.GenericAPIError{Code: "AccessDeniedException"})
	out, m := h.run(t, task)
	c, ok := check(m, "api", "scan promote")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "ecr:DescribeImageScanFindings failed: AccessDeniedException") {
		t.Fatalf("State = %q, check = %+v (%v)", out.State, c, ok)
	}
}

func TestPromotePlanWithoutAGateReadsNoFindings(t *testing.T) {
	h, task := newPromoteHarness(t, promoteSteps())
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if n := h.world.Count("DescribeImageScanFindings"); n != 0 {
		t.Errorf("the plan read the findings %d times without a gate", n)
	}
	if _, ok := check(m, "api", "scan promote"); ok || h.planStep(t, m).Scan != nil {
		t.Error("a plan without a gate has no scan check and no scan")
	}
}

func TestPromotePlanReadsTheFindingsOnce(t *testing.T) {
	// The deploy's image check and the step's own plan share one answer.
	h, task := newPromoteHarness(t, gateSteps(spec.ScanGate{FailOn: "critical"}))
	h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, completeScan("LOW"))
	if out, _ := h.run(t, task); out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if n := h.world.Count("DescribeImageScanFindings"); n != 1 {
		t.Errorf("the findings were read %d times, want 1", n)
	}
}

const signingProfile = "arn:aws:signer:eu-central-1:333344445555:/signing-profiles/release"

func signingSteps(wait time.Duration) []spec.Step {
	steps := promoteSteps()
	steps[0].SignedBy = &spec.SignedBy{Profile: signingProfile, Wait: wait}
	return steps
}

func signingRecord(status ecrtypes.SigningStatus, code, reason string) *ecr.DescribeImageSigningStatusOutput {
	entry := ecrtypes.ImageSigningStatus{SigningProfileArn: aws.String(signingProfile), Status: status}
	if code != "" {
		entry.FailureCode = aws.String(code)
		entry.FailureReason = aws.String(reason)
	}
	return &ecr.DescribeImageSigningStatusOutput{SigningStatuses: []ecrtypes.ImageSigningStatus{entry}}
}

func TestPromotePlanShowsTheSigningStatus(t *testing.T) {
	cases := []struct {
		name     string
		record   *ecr.DescribeImageSigningStatusOutput
		status   string
		failed   bool
		fragment string
	}{
		{"complete", signingRecord(ecrtypes.SigningStatusComplete, "", ""), manifest.SigningComplete, false, "signed by " + signingProfile + " (ECR managed signing record COMPLETE)"},
		{"pending", signingRecord(ecrtypes.SigningStatusInProgress, "", ""), manifest.SigningPending, false, "ECR is still signing %DIGEST%; the leg waits up to 4m0s"},
		{"failed", signingRecord(ecrtypes.SigningStatusFailed, "SIGNER_ERROR", "no key"), manifest.SigningFailed, true, "FAILED (SIGNER_ERROR): no key"},
		{"missing", nil, manifest.SigningMissing, true, "no ECR signing record for " + signingProfile},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newPromoteHarness(t, signingSteps(4*time.Minute))
			h.world.SetSigning(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, tc.record)
			out, m := h.run(t, task)
			c, ok := check(m, "api", "signature promote")
			want := strings.ReplaceAll(tc.fragment, "%DIGEST%", h.digest)
			if !ok || (c.Status == "failed") != tc.failed || (out.State == "failed") != tc.failed || !strings.Contains(c.Detail, want) {
				t.Fatalf("State = %q, check = %+v (%v), want detail containing %q", out.State, c, ok, want)
			}
			signing := h.planStep(t, m).Signing
			if signing == nil || signing.Status != tc.status || signing.Profile != signingProfile || signing.Wait != 4*time.Minute {
				t.Errorf("Signing = %+v", signing)
			}
		})
	}
}

func TestPromotePlanSigningWaitDefaults(t *testing.T) {
	h, task := newPromoteHarness(t, signingSteps(0))
	h.world.SetSigning(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, signingRecord(ecrtypes.SigningStatusComplete, "", ""))
	_, m := h.run(t, task)
	if signing := h.planStep(t, m).Signing; signing == nil || signing.Wait != spec.DefaultSigningWait {
		t.Errorf("Signing = %+v", signing)
	}
}

func TestPromotePlanWithoutSignedByNeverReadsTheSigningStatus(t *testing.T) {
	h, task := newPromoteHarness(t, promoteSteps())
	out, m := h.run(t, task)
	if out.State != "succeeded" || h.world.Count("DescribeImageSigningStatus") != 0 {
		t.Fatalf("State = %q, reads = %d", out.State, h.world.Count("DescribeImageSigningStatus"))
	}
	if _, ok := check(m, "api", "signature promote"); ok || h.planStep(t, m).Signing != nil {
		t.Error("no signed_by: no check and no signing plan")
	}
}

func TestPromotePlanFailsWhenTheSigningStatusCannotBeRead(t *testing.T) {
	h, task := newPromoteHarness(t, signingSteps(0))
	h.world.SetSigningError(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, &smithy.GenericAPIError{Code: "AccessDeniedException"})
	out, m := h.run(t, task)
	c, ok := check(m, "api", "signature promote")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "ecr:DescribeImageSigningStatus failed: AccessDeniedException") {
		t.Fatalf("State = %q, check = %+v (%v)", out.State, c, ok)
	}
}

// Copying an image that is already in the service's repository into more
// regions is a valid promote.
func TestPromotePlanPassesWhenTheSourceIsTheDestinationButRegionsAreAdded(t *testing.T) {
	steps := regionSteps(extraRegionA)
	steps[0].From, steps[0].FromAccount, steps[0].FromRegion = apiRepoName, account, region
	h, task := newPromoteHarness(t, steps)
	h.addRegion(extraRegionA)
	h.world.PushImage(account, region, apiRepoName, []byte("config"), [][]byte{[]byte("layer one"), []byte("layer two")}, "1.4.3")
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	step := h.planStep(t, m)
	if len(step.Regions) != 1 || step.Regions[0].Region != extraRegionA || step.Regions[0].Outcome != "copy" {
		t.Errorf("Regions = %+v", step.Regions)
	}
}

// The regions are checked in order, and the first that fails ends the checks.
func TestPromotePlanStopsAtTheFirstFailingExtraRegion(t *testing.T) {
	h, task := newPromoteHarness(t, regionSteps(extraRegionA, extraRegionB))
	h.addRegion(extraRegionA) // extraRegionB sorts first and has no repository
	out, m := h.run(t, task)
	if out.State != "failed" {
		t.Fatalf("State = %q", out.State)
	}
	if c, ok := check(m, "api", "destination ready promote "+extraRegionB); !ok || c.Status != "failed" {
		t.Errorf("check of %s = %+v (%v)", extraRegionB, c, ok)
	}
	for _, call := range h.world.Calls() {
		if strings.Contains(call, "/"+extraRegionA+"/") {
			t.Errorf("%s was read after the first region failed: %s", extraRegionA, call)
		}
	}
	if _, ok := check(m, "api", "destination ready promote "+extraRegionA); ok {
		t.Errorf("the second region has a check although the first failed")
	}
}
