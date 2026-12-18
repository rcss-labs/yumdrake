package snykfake_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/snyk/snykfake"
)

const (
	token = "FAKE-TOKEN-VALUE-9876"
	org   = "0a1b2c3d-4e5f-6789-abcd-ef0123456789"
)

func TestFakeRequiresToken(t *testing.T) {
	f := snykfake.New(t, token, org)
	bad, err := snyk.NewWithBase(f.URL(), org, "WRONG-TOKEN-VALUE", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Org(context.Background()); snyk.StatusOf(err) != http.StatusUnauthorized {
		t.Errorf("REST with a wrong token: %v", err)
	}
	if _, err := bad.SnapshotIssues(context.Background(), "p", "s"); snyk.StatusOf(err) != http.StatusUnauthorized {
		t.Errorf("v1 with a wrong token: %v", err)
	}
	good, _ := snyk.NewWithBase(f.URL(), org, token, nil)
	if _, err := good.Org(context.Background()); err != nil {
		t.Errorf("right token: %v", err)
	}
	other, _ := snyk.NewWithBase(f.URL(), "ffffffff-4e5f-6789-abcd-ef0123456789", token, nil)
	if _, err := other.Org(context.Background()); snyk.StatusOf(err) != http.StatusNotFound {
		t.Errorf("wrong org: %v", err)
	}
}

func TestFakeServesEndpoints(t *testing.T) {
	ctx := context.Background()
	f := snykfake.New(t, token, org)
	c, err := snyk.NewWithBase(f.URL(), org, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.SetOrg(snyk.Org{ID: org, Name: "Acme", Slug: "acme"})
	f.SetPageSize(2)
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("sha256:img%d", i)
		f.AddImage(snyk.ContainerImage{ID: id, Names: []string{"repo:" + id}, Platform: "linux/amd64"})
	}
	f.AddTargetRef("sha256:img0", snyk.ImageTargetRef{TargetID: "t1", TargetReference: "1.0", Platform: "linux/amd64"})
	f.AddProject("t1", snyk.Project{ID: "p1", Name: "a", Type: "deb", Origin: "ecr", TargetReference: "1.0", Status: "active"})
	f.AddProject("t1", snyk.Project{ID: "p2", Name: "b", Type: "npm", Origin: "ecr", TargetReference: "2.0", Status: "inactive"})
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	f.AddSnapshot("p1", snyk.Snapshot{ID: "old", Created: now.Add(-time.Hour), ImageID: "sha256:img0", ImageTag: "1.0"})
	f.AddSnapshot("p1", snyk.Snapshot{ID: "new", Created: now, ImageID: "sha256:img0", ImageTag: "1.0", ImagePlatform: "linux/amd64"})
	f.AddSnapshot("p1", snyk.Snapshot{ID: "foreign", Created: now.Add(time.Hour), ImageID: "sha256:other", ImageTag: "1.0"})
	issue := snyk.Issue{ID: "SNYK-1", IssueType: "vuln", PkgName: "openssl", PkgVersions: []string{"1"}, Title: "t", Severity: "high",
		URL: "u", CVEs: []string{"CVE-1"}, Ignored: true, FixedIn: []string{"2"}}
	f.SetIssues("p1", "new", []snyk.Issue{issue})

	got, err := c.Org(ctx)
	if err != nil || got.Name != "Acme" || got.Slug != "acme" {
		t.Errorf("Org = %+v, %v", got, err)
	}

	all, err := c.ContainerImages(ctx, []string{"sha256:img0", "sha256:img1", "sha256:img2", "sha256:img3", "sha256:img4"})
	if err != nil || len(all) != 5 {
		t.Fatalf("all images = %d, %v", len(all), err)
	}
	if one, err := c.ContainerImages(ctx, []string{"sha256:img3", "sha256:nope"}); err != nil || len(one) != 1 || one[0].ID != "sha256:img3" {
		t.Errorf("filtered images = %+v, %v", one, err)
	}
	refs, err := c.ImageTargetRefs(ctx, "sha256:img0")
	if err != nil || len(refs) != 1 || refs[0].TargetID != "t1" || refs[0].TargetReference != "1.0" {
		t.Errorf("refs = %+v, %v", refs, err)
	}
	if _, err := c.ImageTargetRefs(ctx, "sha256:unknown"); snyk.StatusOf(err) != http.StatusNotFound {
		t.Errorf("unknown image: %v", err)
	}
	projects, err := c.Projects(ctx, "t1", "")
	if err != nil || len(projects) != 2 {
		t.Errorf("projects = %+v, %v", projects, err)
	}
	if projects, err = c.Projects(ctx, "t1", "1.0"); err != nil || len(projects) != 1 || projects[0].ID != "p1" || projects[0].Status != "active" {
		t.Errorf("filtered projects = %+v, %v", projects, err)
	}
	snaps, err := c.Snapshots(ctx, "p1", "sha256:img0")
	if err != nil || len(snaps) != 2 || snaps[0].ID != "new" || snaps[1].ID != "old" || snaps[0].ImagePlatform != "linux/amd64" {
		t.Errorf("snapshots = %+v, %v", snaps, err)
	}
	issues, err := c.SnapshotIssues(ctx, "p1", "new")
	if err != nil || len(issues) != 1 || issues[0].ID != "SNYK-1" || !issues[0].Ignored || issues[0].CVEs[0] != "CVE-1" || issues[0].FixedIn[0] != "2" {
		t.Errorf("issues = %+v, %v", issues, err)
	}

	// Page size 2 over 5 images took 3 requests; paths are recorded without query.
	count := 0
	for _, r := range f.Requests() {
		if r == "GET /rest/orgs/"+org+"/container_images" {
			count++
		}
	}
	if count != 3+1 { // 3 pages for "all", 1 for the filtered lookup
		t.Errorf("container_images requests = %d, want 4 (%v)", count, f.Requests())
	}
	if f.Requests()[0] != "GET /rest/orgs/"+org {
		t.Errorf("first request = %q", f.Requests()[0])
	}

	// Scripted failures hit once, then stop.
	f.FailNext("/rest/orgs/"+org+"/projects", http.StatusServiceUnavailable)
	if _, err := c.Projects(ctx, "t1", ""); snyk.StatusOf(err) != http.StatusServiceUnavailable {
		t.Errorf("FailNext: %v", err)
	}
	if _, err := c.Projects(ctx, "t1", ""); err != nil {
		t.Errorf("after FailNext: %v", err)
	}
	f.RedirectNext("/rest/orgs/"+org, "https://example.invalid/x")
	if _, err := c.Org(ctx); snyk.StatusOf(err) != http.StatusFound || !strings.Contains(err.Error(), "redirect") {
		t.Errorf("RedirectNext: %v", err)
	}
}
