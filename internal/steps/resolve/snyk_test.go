package resolve_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// snykStub is an in-memory snyk.API: one project per tested image, found
// through one target, holding the issues set for the image's config digest.
type snykStub struct {
	issues map[string][]snyk.Issue // by config digest; an absent image is unknown to Snyk
	err    error                   // answered by every call
	calls  int
}

func (s *snykStub) Org(context.Context) (snyk.Org, error) { return snyk.Org{}, s.err }

func (s *snykStub) ContainerImages(_ context.Context, ids []string) ([]snyk.ContainerImage, error) {
	s.calls++
	var out []snyk.ContainerImage
	for _, id := range ids {
		if _, ok := s.issues[id]; ok {
			out = append(out, snyk.ContainerImage{ID: id})
		}
	}
	return out, s.err
}

func (s *snykStub) ImageTargetRefs(context.Context, string) ([]snyk.ImageTargetRef, error) {
	return []snyk.ImageTargetRef{{TargetID: "target"}}, nil
}

func (s *snykStub) Projects(context.Context, string, string) ([]snyk.Project, error) {
	return []snyk.Project{{ID: "project", Status: "active"}}, nil
}

func (s *snykStub) Snapshots(_ context.Context, _, imageID string) ([]snyk.Snapshot, error) {
	return []snyk.Snapshot{{ID: "snapshot-" + imageID, ImageID: imageID}}, nil
}

func (s *snykStub) SnapshotIssues(_ context.Context, _, snapshot string) ([]snyk.Issue, error) {
	return s.issues[strings.TrimPrefix(snapshot, "snapshot-")], nil
}

// configDigest is the digest of the config blob newPromoteHarness pushes.
func configDigest() string {
	sum := sha256.Sum256([]byte("config"))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func snykVuln(severity string) snyk.Issue {
	return snyk.Issue{ID: "SNYK-" + severity, IssueType: "vuln", PkgName: "openssl", PkgVersions: []string{"3.0"}, Severity: severity, CVEs: []string{"CVE-2026-9000"}}
}

func (h *promoteHarness) useSnyk(api snyk.API) {
	h.deps.Snyk = func(context.Context) (snyk.API, error) { return api, nil }
}

// snykOf is a stub that knows the harness's image and says these severities of it.
func snykOf(severities ...string) *snykStub {
	stub := &snykStub{issues: map[string][]snyk.Issue{configDigest(): nil}}
	for _, severity := range severities {
		stub.issues[configDigest()] = append(stub.issues[configDigest()], snykVuln(severity))
	}
	return stub
}

func bothSourcesSteps(gate spec.ScanGate) []spec.Step {
	gate.Sources = []string{spec.ScanSourceECR, spec.ScanSourceSnyk}
	return gateSteps(gate)
}

const (
	snykSourceRepoURI = "555566667777.dkr.ecr.eu-central-1.amazonaws.com/apps/api"
	noConnectionText  = "the scan names snyk, but no Snyk connection is set up: add it in Admin, Snyk"
)

func TestPlanPromoteScanSnykSource(t *testing.T) {
	t.Run("the worst of both sources decides", func(t *testing.T) {
		h, task := newPromoteHarness(t, bothSourcesSteps(spec.ScanGate{FailOn: "high"}))
		h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, completeScan("LOW"))
		h.useSnyk(snykOf("high"))
		out, m := h.run(t, task)
		c, ok := check(m, "api", "scan promote")
		if out.State != "failed" || !ok || c.Status != "failed" {
			t.Fatalf("State = %q, check = %+v (%v)", out.State, c, ok)
		}
		scan := h.planStep(t, m).Scan
		if scan == nil || scan.Verdict != manifest.ScanFail || scan.Counts["low"] != 1 || scan.Counts["high"] != 1 || len(scan.Sources) != 2 {
			t.Fatalf("Scan = %+v, want both sources' findings and a fail", scan)
		}
		seen := map[string]bool{}
		for _, f := range scan.Findings {
			seen[f.Source] = true
		}
		if !seen["ecr"] || !seen["snyk"] {
			t.Errorf("findings are not tagged by source: %+v", scan.Findings)
		}
	})
	t.Run("a pass names the sources", func(t *testing.T) {
		h, task := newPromoteHarness(t, bothSourcesSteps(spec.ScanGate{FailOn: "critical"}))
		h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, completeScan("LOW"))
		h.useSnyk(snykOf("high"))
		out, m := h.run(t, task)
		c, _ := check(m, "api", "scan promote")
		if out.State != "succeeded" || c.Status != "passed" || !strings.Contains(c.Detail, "ecr, snyk") || !strings.Contains(c.Detail, "found 1 high, 1 low") {
			t.Fatalf("State = %q, check = %+v", out.State, c)
		}
	})
	t.Run("a pending source makes the leg wait", func(t *testing.T) {
		h, task := newPromoteHarness(t, bothSourcesSteps(spec.ScanGate{FailOn: "high"}))
		h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, completeScan())
		h.useSnyk(&snykStub{issues: map[string][]snyk.Issue{}}) // Snyk has not seen the image
		out, m := h.run(t, task)
		c, _ := check(m, "api", "scan promote")
		if scan := h.planStep(t, m).Scan; out.State != "succeeded" || c.Status != "passed" || !strings.Contains(c.Detail, "has not finished") || scan.Verdict != manifest.ScanWait {
			t.Fatalf("State = %q, check = %+v, scan = %+v", out.State, c, scan)
		}
	})
}

func TestPlanPromoteScanSnykWithoutConnectionIsUnreadable(t *testing.T) {
	cases := []struct {
		name string
		snyk func(context.Context) (snyk.API, error)
		want string
	}{
		{"no hook", nil, noConnectionText},
		{"not set up", func(context.Context) (snyk.API, error) {
			return nil, fmt.Errorf("no Snyk connection: %w", store.ErrNotFound)
		}, noConnectionText},
		{"unreadable", func(context.Context) (snyk.API, error) { return nil, errors.New("decrypt failed") }, "could not read the Snyk connection"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newPromoteHarness(t, bothSourcesSteps(spec.ScanGate{FailOn: "high"}))
			h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, completeScan())
			h.deps.Snyk = tc.snyk
			out, m := h.run(t, task)
			c, ok := check(m, "api", "scan promote")
			if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != tc.want {
				t.Fatalf("State = %q, check = %+v (%v), want %q", out.State, c, ok, tc.want)
			}
			if !h.planStep(t, m).Unreadable {
				t.Error("a gate that cannot be read makes the plan unreadable")
			}
		})
	}
}

func TestPlanPromoteScanSnykRefusedTokenNamesAdmin(t *testing.T) {
	for status, want := range map[int]string{401: "refused", 403: "not allowed"} {
		h, task := newPromoteHarness(t, bothSourcesSteps(spec.ScanGate{FailOn: "high"}))
		h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, completeScan())
		h.useSnyk(&snykStub{err: &snyk.APIError{Method: "GET", Path: "/rest/x", Status: status}})
		_, m := h.run(t, task)
		c, _ := check(m, "api", "scan promote")
		if c.Status != "failed" || !strings.Contains(c.Detail, "Admin, Snyk") || !strings.Contains(c.Detail, want) {
			t.Errorf("status %d: check = %+v", status, c)
		}
	}
}

func TestPlanPromoteScanECROnlyUnchanged(t *testing.T) {
	for _, sources := range [][]string{nil, {spec.ScanSourceECR}} {
		h, task := newPromoteHarness(t, gateSteps(spec.ScanGate{FailOn: "high", Sources: sources}))
		h.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, h.digest, completeScan("LOW"))
		h.deps.Snyk = func(context.Context) (snyk.API, error) {
			t.Fatal("Snyk was asked for an ECR-only gate")
			return nil, nil
		}
		out, m := h.run(t, task)
		c, _ := check(m, "api", "scan promote")
		if out.State != "succeeded" || !strings.HasSuffix(c.Detail, "; found 1 low") || strings.Contains(c.Detail, "sources") {
			t.Errorf("sources %v: State = %q, check = %+v", sources, out.State, c)
		}
	}
}

// snykCheckSteps is a job of one snyk-check step on the image.
func snykCheckSteps(image string, gate spec.ScanGate) []spec.Step {
	gate.Sources = []string{spec.ScanSourceSnyk}
	return []spec.Step{{Name: "check", Use: spec.UseSnykCheck, Group: "all", Image: image, Scan: &gate}}
}

// newSnykHarness is the promote harness for a job that has no promote: the
// service's own image check needs the version in its repository.
func newSnykHarness(t *testing.T, steps []spec.Step) (*promoteHarness, queue.Claimed) {
	t.Helper()
	h, task := newPromoteHarness(t, steps)
	h.world.PushImage(account, region, apiRepoName, []byte("deployed config"), [][]byte{[]byte("deployed layer")}, "1.4.3")
	return h, task
}

func (h *promoteHarness) snykStep(t *testing.T, m manifest.Manifest) manifest.StepPlan {
	t.Helper()
	for _, step := range serviceOf(t, m, "api").Steps {
		if step.Use == spec.UseSnykCheck {
			return step
		}
	}
	t.Fatal("the plan has no snyk-check step")
	return manifest.StepPlan{}
}

func TestPlanSnykCheckTag(t *testing.T) {
	h, task := newSnykHarness(t, snykCheckSteps(snykSourceRepoURI+":1.4.3", spec.ScanGate{FailOn: "high"}))
	h.useSnyk(snykOf("low"))
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	step := h.snykStep(t, m)
	want := manifest.SnykCheckPlan{Account: buildAccount, Region: promoteSourceRegion, Repository: apiSourceRepo, Reference: "1.4.3"}
	if step.Digest != h.digest || step.SnykCheck == nil || *step.SnykCheck != want || step.Unreadable {
		t.Errorf("step = %+v, SnykCheck = %+v, want digest %s and %+v", step, step.SnykCheck, h.digest, want)
	}
	if step.Scan == nil || step.Scan.Verdict != manifest.ScanPass || len(step.Scan.Sources) != 1 || step.Scan.Sources[0].Source != "snyk" {
		t.Errorf("Scan = %+v", step.Scan)
	}
	c, ok := check(m, "api", "snyk check")
	if !ok || c.Status != "passed" || !strings.Contains(c.Detail, "found 1 low") {
		t.Errorf("snyk check = %+v (%v)", c, ok)
	}
}

func TestPlanSnykCheckDigest(t *testing.T) {
	h, task := newSnykHarness(t, promoteSteps())
	task = withJobSteps(t, task, snykCheckSteps(snykSourceRepoURI+"@"+h.digest, spec.ScanGate{FailOn: "high"}))
	h.useSnyk(snykOf())
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	step := h.snykStep(t, m)
	if step.Digest != h.digest || step.SnykCheck == nil || step.SnykCheck.Reference != h.digest || step.SnykCheck.Repository != apiSourceRepo {
		t.Errorf("step = %+v, SnykCheck = %+v", step, step.SnykCheck)
	}
	// A digest that is not in the repository fails the image check.
	h2, task2 := newSnykHarness(t, snykCheckSteps(snykSourceRepoURI+"@sha256:"+strings.Repeat("a", 64), spec.ScanGate{FailOn: "high"}))
	h2.useSnyk(snykOf())
	_, m2 := h2.run(t, task2)
	c, ok := check(m2, "api", "image readable check")
	if !ok || c.Status != "failed" || !h2.snykStep(t, m2).Unreadable {
		t.Errorf("unknown digest: check = %+v (%v)", c, ok)
	}
}

func TestPlanSnykCheckMissingImage(t *testing.T) {
	h, task := newSnykHarness(t, snykCheckSteps(snykSourceRepoURI+":9.9.9", spec.ScanGate{FailOn: "high"}))
	h.useSnyk(snykOf())
	out, m := h.run(t, task)
	c, ok := check(m, "api", "image readable check")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "no image with tag 9.9.9 in repository apps/api") {
		t.Fatalf("State = %q, check = %+v (%v)", out.State, c, ok)
	}
	if step := h.snykStep(t, m); !step.Unreadable || step.Digest != "" {
		t.Errorf("a failed plan pins nothing: %+v", step)
	}
	if _, ok := check(m, "api", "snyk check"); ok {
		t.Error("no scan is read without an image")
	}
}

func TestPlanSnykCheckPending(t *testing.T) {
	h, task := newSnykHarness(t, snykCheckSteps(snykSourceRepoURI+":1.4.3", spec.ScanGate{FailOn: "high"}))
	h.useSnyk(&snykStub{issues: map[string][]snyk.Issue{}})
	out, m := h.run(t, task)
	c, ok := check(m, "api", "snyk check")
	step := h.snykStep(t, m)
	if out.State != "succeeded" || !ok || c.Status != "passed" || !strings.Contains(c.Detail, "has not finished") || !strings.Contains(c.Detail, "10m0s") ||
		step.Scan.Verdict != manifest.ScanWait || step.Unreadable {
		t.Fatalf("State = %q, check = %+v, scan = %+v", out.State, c, step.Scan)
	}
}

func TestPlanSnykCheckFailVerdictFailsCheckOnly(t *testing.T) {
	h, task := newSnykHarness(t, snykCheckSteps(snykSourceRepoURI+":1.4.3", spec.ScanGate{FailOn: "high"}))
	h.useSnyk(snykOf("critical"))
	out, m := h.run(t, task)
	c, ok := check(m, "api", "snyk check")
	step := h.snykStep(t, m)
	if out.State != "failed" || !ok || c.Status != "failed" {
		t.Fatalf("State = %q, check = %+v (%v)", out.State, c, ok)
	}
	if step.Unreadable || step.Digest != h.digest || step.Scan.Verdict != manifest.ScanFail {
		t.Errorf("the plan stays readable: %+v", step)
	}
	// Nothing in ECR was changed or scanned.
	if n := h.world.Count("DescribeImageScanFindings"); n != 0 {
		t.Errorf("ECR's findings were read %d times for a Snyk-only gate", n)
	}
}

func TestPlanSnykCheckNoConnection(t *testing.T) {
	h, task := newSnykHarness(t, snykCheckSteps(snykSourceRepoURI+":1.4.3", spec.ScanGate{FailOn: "high"}))
	out, m := h.run(t, task)
	c, ok := check(m, "api", "snyk check")
	if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != noConnectionText || !h.snykStep(t, m).Unreadable {
		t.Fatalf("State = %q, check = %+v (%v)", out.State, c, ok)
	}
}

// withSteps replaces the job's steps in a claimed task.
func withJobSteps(t *testing.T, task queue.Claimed, steps []spec.Step) queue.Claimed {
	t.Helper()
	task.Run.JobSnapshot = mustJSON(t, spec.Job{ID: testJobID, Groups: []spec.Group{{ID: "all", Services: []string{"api"}}}, Steps: steps})
	return task
}
