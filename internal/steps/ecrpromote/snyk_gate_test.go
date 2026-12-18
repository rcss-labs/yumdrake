package ecrpromote_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/rcss-labs/yumdrake/internal/ecrimage/ecrfake"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// snykStub is an in-memory snyk.API that knows images by config digest.
type snykStub struct {
	images    map[string]bool
	issues    []snyk.Issue
	imagesErr error
}

func (s *snykStub) Org(context.Context) (snyk.Org, error) { return snyk.Org{}, nil }

func (s *snykStub) ContainerImages(_ context.Context, ids []string) ([]snyk.ContainerImage, error) {
	var out []snyk.ContainerImage
	for _, id := range ids {
		if s.images[id] {
			out = append(out, snyk.ContainerImage{ID: id})
		}
	}
	return out, s.imagesErr
}

func (s *snykStub) ImageTargetRefs(_ context.Context, id string) ([]snyk.ImageTargetRef, error) {
	return []snyk.ImageTargetRef{{TargetID: "t1", TargetReference: "1.0"}}, nil
}

func (s *snykStub) Projects(context.Context, string, string) ([]snyk.Project, error) {
	return []snyk.Project{{ID: "p1", Status: "active"}}, nil
}

func (s *snykStub) Snapshots(_ context.Context, _, imageID string) ([]snyk.Snapshot, error) {
	return []snyk.Snapshot{{ID: "s1", ImageID: imageID, Created: time.Unix(100, 0)}}, nil
}

func (s *snykStub) SnapshotIssues(context.Context, string, string) ([]snyk.Issue, error) {
	return s.issues, nil
}

func snykVuln(cve, severity string) snyk.Issue {
	return snyk.Issue{ID: "SNYK-" + cve, IssueType: "vuln", PkgName: "openssl", PkgVersions: []string{"3.0.1"}, Severity: severity, CVEs: []string{cve}}
}

var snykGate = manifest.ScanGate{FailOn: "critical", Sources: []string{manifest.ScanSourceSnyk}}

// withSnyk gives the fixture a Snyk connection that knows the source image.
func (f *fixture) withSnyk(known bool, issues ...snyk.Issue) *snykStub {
	stub := &snykStub{images: map[string]bool{}, issues: issues}
	if known {
		stub.images[ecrfake.Digest(configBlob)] = true
	}
	f.deps.Snyk = func(context.Context) (snyk.API, error) { return stub, nil }
	return stub
}

func TestGateSnykSourceFailsOnFinding(t *testing.T) {
	f := newFixture(t)
	f.withSnyk(true, snykVuln("CVE-2024-9", "critical"))
	f.gated(snykGate, nil)
	out := f.run()
	f.want(out, "failed")
	if !strings.HasPrefix(out.FailureShort, "scan gate: ") || !strings.Contains(f.log(), "CVE-2024-9 critical openssl 3.0.1") {
		t.Errorf("short = %q\nlog:\n%s", out.FailureShort, f.log())
	}
	if n := f.world.Count("DescribeImageScanFindings"); n != 0 {
		t.Errorf("ECR's scan was read %d times for a gate that names only snyk", n)
	}
	f.noWrites()
}

func TestGateSnykSourcePassesAndCopies(t *testing.T) {
	f := newFixture(t)
	f.withSnyk(true, snykVuln("CVE-2024-1", "low"))
	f.gated(snykGate, nil)
	out := f.run()
	f.want(out, "succeeded")
	res := f.result(out)
	if res.Scan == nil || res.Scan.Verdict != manifest.ScanPass || len(res.Scan.Findings) != 1 || res.Scan.Findings[0].Source != manifest.ScanSourceSnyk {
		t.Errorf("result scan = %+v", res.Scan)
	}
}

func TestGateSnykSourceWaitsThenUnscanned(t *testing.T) {
	f := newFixture(t)
	f.withSnyk(false)
	gate := snykGate
	gate.Wait = 5 * time.Minute
	clock := f.gated(gate, nil)
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "the scan did not finish within 5m0s") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if clock.Sleeps() == 0 {
		t.Error("the leg did not wait for Snyk")
	}
	f.noWrites()
}

func TestGateSnykSourceBothSourcesJudgedTogether(t *testing.T) {
	f := newFixture(t)
	f.withSnyk(true, snykVuln("CVE-2024-9", "critical"))
	gate := manifest.ScanGate{FailOn: "critical", Sources: []string{manifest.ScanSourceECR, manifest.ScanSourceSnyk}}
	f.gated(gate, scanComplete(finding("CVE-2024-1", ecrtypes.FindingSeverityLow)))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(f.log(), "CVE-2024-9") {
		t.Errorf("log:\n%s", f.log())
	}
	f.noWrites()
}

func TestGateSnykWithoutConnectionFails(t *testing.T) {
	f := newFixture(t)
	f.gated(snykGate, nil) // Deps.Snyk is nil
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "the scan names snyk, but this runner has no Snyk connection" {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()

	f = newFixture(t)
	f.deps.Snyk = func(context.Context) (snyk.API, error) {
		return nil, fmt.Errorf("no Snyk connection: add it in Admin, Snyk: %w", store.ErrNotFound)
	}
	f.gated(snykGate, nil)
	out = f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "has no Snyk connection") || !strings.Contains(out.FailureDetail, "Admin, Snyk") {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
	f.noWrites()

	// Any other error is a load failure, not a missing connection.
	f = newFixture(t)
	f.deps.Snyk = func(context.Context) (snyk.API, error) { return nil, errors.New("database is down") }
	f.gated(snykGate, nil)
	out = f.run()
	f.want(out, "failed")
	if out.FailureShort != "could not load the Snyk connection" || !strings.Contains(out.FailureDetail, "database is down") {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
	f.noWrites()
}

func TestGateSnykAuthErrorNamesAdmin(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		f := newFixture(t)
		stub := f.withSnyk(true)
		stub.imagesErr = &snyk.APIError{Method: "GET", Path: "/rest/orgs/x/container_images", Status: status}
		f.gated(snykGate, nil)
		out := f.run()
		f.want(out, "failed")
		if !strings.Contains(out.FailureShort, "Admin, Snyk") {
			t.Errorf("status %d: short = %q", status, out.FailureShort)
		}
		f.noWrites()
	}
}
