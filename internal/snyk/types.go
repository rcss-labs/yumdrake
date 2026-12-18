package snyk

import (
	"context"
	"time"
)

// API is what Yumdrake reads from Snyk. *Client satisfies it; snykfake
// serves the same endpoints for tests.
type API interface {
	// Org reads the connection's organization (the admin test button).
	Org(ctx context.Context) (Org, error)
	// ContainerImages returns the images Snyk knows among imageIDs (config
	// digests, sha256:…), every page. An unknown ID is simply absent.
	ContainerImages(ctx context.Context, imageIDs []string) ([]ContainerImage, error)
	// ImageTargetRefs returns the targets an image was imported through,
	// every page.
	ImageTargetRefs(ctx context.Context, imageID string) ([]ImageTargetRef, error)
	// Projects returns the projects of a target, narrowed to targetReference
	// when it is not "", every page.
	Projects(ctx context.Context, targetID, targetReference string) ([]Project, error)
	// Snapshots returns the snapshots of a project taken of imageID (a config
	// digest), newest first, every page.
	Snapshots(ctx context.Context, projectID, imageID string) ([]Snapshot, error)
	// SnapshotIssues returns the aggregated issues of one snapshot, ignored
	// ones included (Issue.Ignored says so).
	SnapshotIssues(ctx context.Context, projectID, snapshotID string) ([]Issue, error)
}

// Org is the connection's organization.
type Org struct {
	ID   string
	Name string
	Slug string
}

// ContainerImage is one image Snyk has seen. ID is its image ID: the config
// digest of the image manifest.
type ContainerImage struct {
	ID       string
	Names    []string // registry names, e.g. 123….dkr.ecr….amazonaws.com/apps/api:1.2.3
	Platform string   // e.g. linux/amd64
}

// ImageTargetRef links an image to a target (the repository) and a target
// reference (the tag) it was imported through.
type ImageTargetRef struct {
	TargetID        string
	TargetReference string
	Platform        string
}

// Project is one Snyk project.
type Project struct {
	ID              string
	Name            string
	Type            string // package manager: deb, apk, rpm, linux, npm, …
	Origin          string // ecr, cli, …
	TargetReference string
	Status          string // active or inactive
}

// Snapshot is one test of a project.
type Snapshot struct {
	ID            string
	Created       time.Time
	ImageID       string // config digest of the image tested
	ImageTag      string
	ImagePlatform string
}

// Issue is one aggregated issue of a snapshot.
type Issue struct {
	ID          string // e.g. SNYK-DEBIAN12-OPENSSL-1234567
	IssueType   string // "vuln" or "license"
	PkgName     string
	PkgVersions []string
	Title       string
	Severity    string // lower case: low, medium, high, critical
	URL         string
	CVEs        []string // issueData.identifiers.CVE
	Ignored     bool
	Patched     bool
	FixedIn     []string // fixInfo.fixedIn
}
