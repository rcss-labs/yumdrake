package snykscan

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/snyk"
)

// stub is an in-memory snyk.API.
type stub struct {
	images    map[string]bool                  // known image IDs
	refs      map[string][]snyk.ImageTargetRef // by image ID
	projects  map[string][]snyk.Project        // by target ID
	snapshots map[string][]snyk.Snapshot       // by project ID, newest first, any image
	issues    map[string][]snyk.Issue          // by snapshot ID
	refsErr   error
	snapErr   error
}

func newStub() *stub {
	return &stub{images: map[string]bool{}, refs: map[string][]snyk.ImageTargetRef{}, projects: map[string][]snyk.Project{},
		snapshots: map[string][]snyk.Snapshot{}, issues: map[string][]snyk.Issue{}}
}

func (s *stub) Org(context.Context) (snyk.Org, error) { return snyk.Org{}, nil }

func (s *stub) ContainerImages(_ context.Context, ids []string) ([]snyk.ContainerImage, error) {
	var out []snyk.ContainerImage
	for _, id := range ids {
		if s.images[id] {
			out = append(out, snyk.ContainerImage{ID: id})
		}
	}
	return out, nil
}

func (s *stub) ImageTargetRefs(_ context.Context, id string) ([]snyk.ImageTargetRef, error) {
	return s.refs[id], s.refsErr
}

func (s *stub) Projects(_ context.Context, target, _ string) ([]snyk.Project, error) {
	return s.projects[target], nil
}

// Snapshots ignores imageID and returns every snapshot of the project, so the
// code under test must check the image itself.
func (s *stub) Snapshots(_ context.Context, project, _ string) ([]snyk.Snapshot, error) {
	return s.snapshots[project], s.snapErr
}

func (s *stub) SnapshotIssues(_ context.Context, _, snapshot string) ([]snyk.Issue, error) {
	return s.issues[snapshot], nil
}

const cfg = "sha256:c0nfig"

func single(config string) ecrimage.Image {
	return ecrimage.Image{Digest: "sha256:m", Config: &ecrimage.Descriptor{Digest: config}}
}

// known registers an image with one active project and a snapshot of config.
func (s *stub) known(config, project, snapshot string, issues ...snyk.Issue) {
	s.images[config] = true
	s.refs[config] = append(s.refs[config], snyk.ImageTargetRef{TargetID: "t-" + project, TargetReference: "1.0"})
	s.projects["t-"+project] = []snyk.Project{{ID: project, Status: "active"}}
	s.snapshots[project] = []snyk.Snapshot{{ID: snapshot, ImageID: config, Created: time.Unix(100, 0)}}
	s.issues[snapshot] = issues
}

func vuln(id, cve, severity string) snyk.Issue {
	return snyk.Issue{ID: id, IssueType: "vuln", PkgName: "openssl", PkgVersions: []string{"1.0"}, Severity: severity,
		CVEs: []string{cve}, FixedIn: []string{"1.1"}, URL: "https://snyk.io/" + id}
}

func TestReadMatchesConfigDigestOnly(t *testing.T) {
	s := newStub()
	s.known(cfg, "p1", "s-other", vuln("SNYK-1", "CVE-1", "high"))
	// The same project's newest snapshot is of another image (same tag).
	s.snapshots["p1"] = []snyk.Snapshot{{ID: "s-other", ImageID: "sha256:other", Created: time.Unix(200, 0)}}
	plan, err := Read(context.Background(), s, single(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != manifest.ScanPending || len(plan.Findings) != 0 {
		t.Fatalf("got %+v, want pending without findings", plan)
	}
}

func TestReadPendingWhenUnknownImage(t *testing.T) {
	plan, err := Read(context.Background(), newStub(), single(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != manifest.ScanPending || plan.Reason != "Snyk has not seen image "+cfg {
		t.Fatalf("got %+v", plan)
	}
}

func TestReadPendingWhenNoSnapshot(t *testing.T) {
	s := newStub()
	s.known(cfg, "p1", "s1")
	s.snapshots["p1"] = nil
	plan, err := Read(context.Background(), s, single(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != manifest.ScanPending || plan.Reason != "no Snyk project has tested image "+cfg+" yet" {
		t.Fatalf("got %+v", plan)
	}
	// 404 from the target refs is the same as none.
	s.refsErr = &snyk.APIError{Status: http.StatusNotFound}
	plan, err = Read(context.Background(), s, single(cfg))
	if err != nil || plan.Status != manifest.ScanPending {
		t.Fatalf("404 on refs: %+v, %v", plan, err)
	}
}

func TestReadDropsIgnoredPatchedAndLicence(t *testing.T) {
	s := newStub()
	ignored, patched, licence := vuln("SNYK-2", "CVE-2", "high"), vuln("SNYK-3", "CVE-3", "high"), vuln("SNYK-4", "CVE-4", "high")
	ignored.Ignored, patched.Patched, licence.IssueType = true, true, "license"
	noCVE := vuln("SNYK-5", "", "low")
	noCVE.CVEs = nil
	s.known(cfg, "p1", "s1", vuln("SNYK-1", "CVE-1", "critical"), ignored, patched, licence, noCVE, vuln("SNYK-1", "CVE-1", "critical"))
	plan, err := Read(context.Background(), s, single(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != manifest.ScanComplete || len(plan.Findings) != 2 || plan.Counts["critical"] != 1 || plan.Counts["low"] != 1 {
		t.Fatalf("got %+v", plan)
	}
	first := plan.Findings[0]
	want := manifest.ScanFinding{Source: "snyk", CVE: "CVE-1", Severity: "critical", Package: "openssl", Version: "1.0", FixedVersion: "1.1", URI: "https://snyk.io/SNYK-1"}
	if first != want {
		t.Fatalf("got %+v, want %+v", first, want)
	}
	if plan.Findings[1].CVE != "SNYK-5" {
		t.Fatalf("a finding without a CVE should use the issue ID, got %+v", plan.Findings[1])
	}
}

func TestReadListNeedsEveryChild(t *testing.T) {
	s := newStub()
	s.known("sha256:a", "pa", "sa", vuln("SNYK-1", "CVE-1", "high"))
	s.known("sha256:b", "pb", "sb", vuln("SNYK-2", "CVE-2", "low"))
	list := ecrimage.Image{Digest: "sha256:l", Children: []ecrimage.Image{single("sha256:a"), single("sha256:b")}}
	plan, err := Read(context.Background(), s, list)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != manifest.ScanComplete || len(plan.Findings) != 2 {
		t.Fatalf("both seen: %+v", plan)
	}
	list.Children = append(list.Children, single("sha256:never"))
	plan, err = Read(context.Background(), s, list)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != manifest.ScanPending {
		t.Fatalf("a child Snyk has not seen must make it pending, got %+v", plan)
	}
	list.Children = []ecrimage.Image{single("sha256:a"), {Digest: "sha256:x"}}
	plan, _ = Read(context.Background(), s, list)
	if plan.Status != manifest.ScanUnscanned || plan.Reason != "the image has no config" {
		t.Fatalf("a child without config is unscanned, got %+v", plan)
	}
}

func TestReadReturnsAuthError(t *testing.T) {
	s := newStub()
	s.known(cfg, "p1", "s1")
	s.snapErr = &snyk.APIError{Status: http.StatusUnauthorized}
	_, err := Read(context.Background(), s, single(cfg))
	var apiErr *snyk.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Fatalf("got %v, want the 401 back", err)
	}
}

func TestReadSkipsRefsWithoutTarget(t *testing.T) {
	s := newStub()
	s.images[cfg] = true
	s.refs[cfg] = []snyk.ImageTargetRef{{TargetID: "", TargetReference: "1.0"}}
	// Projects("", "") would list the whole org; its projects must not count.
	s.projects[""] = []snyk.Project{{ID: "other", Status: "active"}}
	s.snapshots["other"] = []snyk.Snapshot{{ID: "s-other", ImageID: cfg, Created: time.Unix(100, 0)}}
	s.issues["s-other"] = []snyk.Issue{vuln("SNYK-1", "CVE-1", "critical")}
	plan, err := Read(context.Background(), s, single(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != manifest.ScanPending || len(plan.Findings) != 0 {
		t.Fatalf("got %+v, want pending without findings", plan)
	}
}

func TestReadIgnoresInactiveProject(t *testing.T) {
	s := newStub()
	s.known(cfg, "p1", "s1", vuln("SNYK-1", "CVE-1", "critical"))
	s.projects["t-p1"] = []snyk.Project{{ID: "p1", Status: "inactive"}}
	plan, err := Read(context.Background(), s, single(cfg))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Status != manifest.ScanPending || len(plan.Findings) != 0 {
		t.Fatalf("got %+v, want pending without findings", plan)
	}
}
