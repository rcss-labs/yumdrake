// Package snykscan reads the Snyk Container findings of one image. An image
// is matched by its config digest (Snyk's image ID), never by tag: a tag can
// point at another image than the one being deployed, and an old scan of it
// must not approve the new one.
package snykscan

import (
	"context"
	"net/http"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrscan"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/snyk"
)

const (
	issueVuln       = "vuln"
	projectInactive = "inactive"
)

type imageRead struct {
	status   string
	reason   string
	findings []manifest.ScanFinding
}

var statusWorse = map[string]int{manifest.ScanComplete: 0, manifest.ScanPending: 1, manifest.ScanUnscanned: 2}

// Read reads what Snyk says about an image, or about every image of a list,
// as a ScanPlan without Gate, Verdict or Sources: Status is complete only when
// Snyk has tested every image (pending when it has not, unscanned when an
// image has no config); the worst status of a list wins. A 404 from Snyk
// means "not yet" (pending); any other error is returned as it is.
func Read(ctx context.Context, api snyk.API, image ecrimage.Image) (manifest.ScanPlan, error) {
	images := []ecrimage.Image{image}
	if image.Index() {
		images = image.Children
	}
	plan := manifest.ScanPlan{Status: manifest.ScanComplete, Counts: map[string]int{}}
	var all []manifest.ScanFinding
	for i, one := range images {
		read, err := readImage(ctx, api, one)
		if err != nil {
			return manifest.ScanPlan{}, err
		}
		if i == 0 || statusWorse[read.status] > statusWorse[plan.Status] {
			plan.Status, plan.Reason = read.status, read.reason
		}
		all = append(all, read.findings...)
	}
	if plan.Status != manifest.ScanComplete {
		return plan, nil
	}
	all = dedupe(all)
	for _, f := range all {
		plan.Counts[f.Severity]++
	}
	plan.Findings, plan.Truncated = ecrscan.SortAndCut(all)
	return plan, nil
}

func readImage(ctx context.Context, api snyk.API, image ecrimage.Image) (imageRead, error) {
	if image.Config == nil {
		return imageRead{status: manifest.ScanUnscanned, reason: "the image has no config"}, nil
	}
	config := image.Config.Digest
	known, err := api.ContainerImages(ctx, []string{config})
	if err != nil {
		return imageRead{}, err
	}
	found := false
	for _, c := range known {
		found = found || c.ID == config
	}
	if !found {
		return imageRead{status: manifest.ScanPending, reason: "Snyk has not seen image " + config}, nil
	}
	notYet := imageRead{status: manifest.ScanPending, reason: "no Snyk project has tested image " + config + " yet"}
	refs, err := api.ImageTargetRefs(ctx, config)
	if err != nil {
		if snyk.StatusOf(err) == http.StatusNotFound {
			return notYet, nil
		}
		return imageRead{}, err
	}
	tested := false
	var result imageRead
	seenProject := map[string]bool{}
	for _, ref := range refs {
		if ref.TargetID == "" {
			continue // an empty target would list every project of the org
		}
		projects, err := api.Projects(ctx, ref.TargetID, ref.TargetReference)
		if err != nil {
			return imageRead{}, err
		}
		for _, project := range projects {
			if project.Status == projectInactive || seenProject[project.ID] {
				continue
			}
			seenProject[project.ID] = true
			snapshot, ok, err := newestSnapshot(ctx, api, project.ID, config)
			if err != nil {
				if snyk.StatusOf(err) == http.StatusNotFound {
					continue
				}
				return imageRead{}, err
			}
			if !ok {
				continue
			}
			issues, err := api.SnapshotIssues(ctx, project.ID, snapshot.ID)
			if err != nil {
				return imageRead{}, err
			}
			tested = true
			result.findings = append(result.findings, findings(issues)...)
		}
	}
	if !tested {
		return notYet, nil
	}
	result.status = manifest.ScanComplete
	return result, nil
}

// newestSnapshot returns the newest snapshot of the project that tested
// exactly this config digest; it checks the snapshot's own image ID rather
// than trusting the filter of the request.
func newestSnapshot(ctx context.Context, api snyk.API, projectID, config string) (snyk.Snapshot, bool, error) {
	snapshots, err := api.Snapshots(ctx, projectID, config)
	if err != nil {
		return snyk.Snapshot{}, false, err
	}
	var newest snyk.Snapshot
	found := false
	for _, s := range snapshots {
		if s.ImageID != config {
			continue
		}
		if !found || s.Created.After(newest.Created) {
			newest, found = s, true
		}
	}
	return newest, found, nil
}

func findings(issues []snyk.Issue) []manifest.ScanFinding {
	var out []manifest.ScanFinding
	for _, issue := range issues {
		if issue.IssueType != issueVuln || issue.Ignored || issue.Patched {
			continue
		}
		f := manifest.ScanFinding{
			Source: manifest.ScanSourceSnyk, CVE: issue.ID, Severity: issue.Severity, Package: issue.PkgName, URI: issue.URL,
		}
		if len(issue.CVEs) > 0 && issue.CVEs[0] != "" {
			f.CVE = issue.CVEs[0]
		}
		if len(issue.PkgVersions) > 0 {
			f.Version = issue.PkgVersions[0]
		}
		if len(issue.FixedIn) > 0 {
			f.FixedVersion = issue.FixedIn[0]
		}
		out = append(out, f)
	}
	return out
}

func dedupe(in []manifest.ScanFinding) []manifest.ScanFinding {
	type id struct{ source, cve, pkg, version string }
	seen := make(map[id]bool, len(in))
	var kept []manifest.ScanFinding
	for _, f := range in {
		key := id{f.Source, f.CVE, f.Package, f.Version}
		if !seen[key] {
			seen[key] = true
			kept = append(kept, f)
		}
	}
	return kept
}
