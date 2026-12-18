// Package ecrscan reads the ECR scan findings of one image by digest and
// judges them against an ecr-promote step's scan gate. Both the plan and the
// leg use it, so they say the same thing about the same answer.
//
// It reads basic and enhanced (Amazon Inspector) findings through
// DescribeImageScanFindings alone. A list (multi-architecture image) is judged
// by the findings of every image in it: ECR scans the images, not the list.
//
// IAM action: ecr:DescribeImageScanFindings on the source repository.
package ecrscan

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// API is the ECR call this package makes. *ecr.Client satisfies it.
type API interface {
	DescribeImageScanFindings(ctx context.Context, in *ecr.DescribeImageScanFindingsInput, opts ...func(*ecr.Options)) (*ecr.DescribeImageScanFindingsOutput, error)
}

const (
	maxPages          = 50
	pageSize          = 1000
	maxReasonDescribe = 200
	notAvailable      = "NotAvailable"
)

// scanRead is what one image's scan said, before it is cut.
type scanRead struct {
	status   string
	reason   string
	findings []manifest.ScanFinding // deduped, unsorted
}

// Read reads every page of the findings of one image digest and returns them
// as a ScanPlan without Gate, Verdict or Reason: Status (ScanComplete,
// ScanPending for ScanNotFoundException, IN_PROGRESS or PENDING, ScanUnscanned
// for FAILED, UNSUPPORTED_IMAGE, SCAN_ELIGIBILITY_EXPIRED,
// FINDINGS_UNAVAILABLE and any other), Counts, and Findings sorted and cut to
// manifest.MaxScanFindings. An AWS error other than ScanNotFoundException is
// returned as it is.
func Read(ctx context.Context, api API, repository ecrimage.Repository, digest string) (manifest.ScanPlan, error) {
	one, err := readFull(ctx, api, repository, digest)
	if err != nil {
		return manifest.ScanPlan{}, err
	}
	return finish([]scanRead{one}), nil
}

// ReadImage is Read for an image or a list: for a list it reads each child and
// merges (the worst status wins: unscanned, then pending, then complete; the
// counts add up; a CVE in one package is listed once).
func ReadImage(ctx context.Context, api API, repository ecrimage.Repository, image ecrimage.Image) (manifest.ScanPlan, error) {
	if !image.Index() {
		return Read(ctx, api, repository, image.Digest)
	}
	reads := make([]scanRead, 0, len(image.Children))
	for _, child := range image.Children {
		one, err := readFull(ctx, api, repository, child.Digest)
		if err != nil {
			return manifest.ScanPlan{}, err
		}
		reads = append(reads, one)
	}
	return finish(reads), nil
}

func readFull(ctx context.Context, api API, repository ecrimage.Repository, digest string) (scanRead, error) {
	var result scanRead
	var token *string
	for page := 0; ; page++ {
		if page == maxPages {
			return scanRead{}, fmt.Errorf("ecrscan: the findings of %s are on more than %d pages", digest, maxPages)
		}
		out, err := api.DescribeImageScanFindings(ctx, &ecr.DescribeImageScanFindingsInput{
			RegistryId:     aws.String(repository.Account),
			RepositoryName: aws.String(repository.Name),
			ImageId:        &ecrtypes.ImageIdentifier{ImageDigest: aws.String(digest)},
			MaxResults:     aws.Int32(pageSize),
			NextToken:      token,
		})
		if err != nil {
			if isScanNotFound(err) {
				return scanRead{status: manifest.ScanPending}, nil
			}
			return scanRead{}, err
		}
		if page == 0 {
			result.status, result.reason = mapStatus(out.ImageScanStatus)
			if result.status != manifest.ScanComplete {
				return result, nil
			}
		}
		if out.ImageScanFindings != nil {
			result.findings = append(result.findings, normalise(out.ImageScanFindings)...)
		}
		if out.NextToken == nil || *out.NextToken == "" {
			result.findings = dedupe(result.findings)
			return result, nil
		}
		token = out.NextToken
	}
}

func isScanNotFound(err error) bool {
	var notFound *ecrtypes.ScanNotFoundException
	if errors.As(err, &notFound) {
		return true
	}
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == "ScanNotFoundException"
}

func mapStatus(status *ecrtypes.ImageScanStatus) (string, string) {
	if status == nil {
		return manifest.ScanPending, ""
	}
	switch status.Status {
	case ecrtypes.ScanStatusComplete, ecrtypes.ScanStatusActive:
		return manifest.ScanComplete, ""
	case ecrtypes.ScanStatusInProgress, ecrtypes.ScanStatusPending:
		return manifest.ScanPending, ""
	}
	reason := string(status.Status)
	if description := []rune(plainText(aws.ToString(status.Description))); len(description) > 0 {
		if len(description) > maxReasonDescribe {
			description = description[:maxReasonDescribe]
		}
		reason += ": " + string(description)
	}
	return manifest.ScanUnscanned, reason
}

// plainText replaces control characters and newlines with spaces: the text is
// AWS's and ends up in logs and screens.
func plainText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}

func normalise(found *ecrtypes.ImageScanFindings) []manifest.ScanFinding {
	var out []manifest.ScanFinding
	for _, f := range found.Findings {
		finding := manifest.ScanFinding{
			CVE: aws.ToString(f.Name), Severity: strings.ToLower(string(f.Severity)), URI: aws.ToString(f.Uri),
		}
		for _, attribute := range f.Attributes {
			switch aws.ToString(attribute.Key) {
			case "package_name":
				finding.Package = aws.ToString(attribute.Value)
			case "package_version":
				finding.Version = aws.ToString(attribute.Value)
			}
		}
		out = append(out, finding)
	}
	for _, f := range found.EnhancedFindings {
		if aws.ToString(f.Status) != "ACTIVE" {
			continue
		}
		finding := manifest.ScanFinding{CVE: aws.ToString(f.Title), Severity: strings.ToLower(aws.ToString(f.Severity))}
		var packages []ecrtypes.VulnerablePackage
		if details := f.PackageVulnerabilityDetails; details != nil {
			if id := aws.ToString(details.VulnerabilityId); id != "" {
				finding.CVE = id
			}
			finding.URI = aws.ToString(details.SourceUrl)
			packages = details.VulnerablePackages
		}
		if len(packages) == 0 {
			out = append(out, finding)
			continue
		}
		for _, p := range packages {
			one := finding
			one.Package, one.Version = aws.ToString(p.Name), aws.ToString(p.Version)
			if fixed := aws.ToString(p.FixedInVersion); fixed != notAvailable {
				one.FixedVersion = fixed
			}
			out = append(out, one)
		}
	}
	return out
}

func dedupe(findings []manifest.ScanFinding) []manifest.ScanFinding {
	type id struct{ cve, pkg, version string }
	seen := make(map[id]bool, len(findings))
	kept := findings[:0:0]
	for _, f := range findings {
		key := id{f.CVE, f.Package, f.Version}
		if !seen[key] {
			seen[key] = true
			kept = append(kept, f)
		}
	}
	return kept
}

// severityOrder puts critical first, then high, medium, low, then the
// severities a gate cannot name (informational, undefined, untriaged), then
// anything else.
func severityOrder(severity string) int {
	if rank := spec.SeverityRank(severity); rank > 0 {
		return 4 - rank
	}
	switch severity {
	case "informational":
		return 4
	case "undefined":
		return 5
	case "untriaged":
		return 6
	}
	return 7
}

var statusWorse = map[string]int{manifest.ScanComplete: 0, manifest.ScanPending: 1, manifest.ScanUnscanned: 2}

// finish merges the reads of one image or of the images of a list into a plan.
func finish(reads []scanRead) manifest.ScanPlan {
	plan := manifest.ScanPlan{Status: manifest.ScanComplete, Counts: map[string]int{}}
	var all []manifest.ScanFinding
	for i, one := range reads {
		if i == 0 || statusWorse[one.status] > statusWorse[plan.Status] {
			plan.Status, plan.Reason = one.status, one.reason
		}
		all = append(all, one.findings...)
	}
	if plan.Status != manifest.ScanComplete {
		return plan
	}
	all = dedupe(all)
	for _, f := range all {
		plan.Counts[f.Severity]++
	}
	plan.Findings, plan.Truncated = SortAndCut(all)
	return plan
}

// SortAndCut sorts findings most severe first, then by CVE, package and
// source, and cuts them to manifest.MaxScanFindings; cut says how many were
// left out. It sorts in place.
func SortAndCut(all []manifest.ScanFinding) (kept []manifest.ScanFinding, cut int) {
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if oa, ob := severityOrder(a.Severity), severityOrder(b.Severity); oa != ob {
			return oa < ob
		}
		if a.CVE != b.CVE {
			return a.CVE < b.CVE
		}
		if a.Package != b.Package {
			return a.Package < b.Package
		}
		return a.Source < b.Source
	})
	if len(all) > manifest.MaxScanFindings {
		cut = len(all) - manifest.MaxScanFindings
		all = all[:manifest.MaxScanFindings]
	}
	return all, cut
}

// Judge fills in seen's Gate, Verdict and Reason from the gate. A pending scan
// is ScanWait; an unscanned image is ScanFail unless AllowUnscanned (then
// ScanPass, saying so); otherwise the most severe finding decides: at or
// above FailOn is ScanFail, else at or above ApproveOn is ScanApprove, else
// ScanPass. Findings of a severity a gate cannot name never decide.
func Judge(gate manifest.ScanGate, seen manifest.ScanPlan) manifest.ScanPlan {
	seen.Gate = gate
	failRank, approveRank := spec.SeverityRank(gate.FailOn), spec.SeverityRank(gate.ApproveOn)
	switch {
	case failRank == 0 && approveRank == 0:
		seen.Verdict, seen.Reason = manifest.ScanPass, "no scan thresholds are set"
	case seen.Status == manifest.ScanPending:
		seen.Verdict, seen.Reason = manifest.ScanWait, "the scan has not finished"
	case seen.Status == manifest.ScanUnscanned:
		what := "not scanned"
		if seen.Reason != "" {
			what += " (" + seen.Reason + ")"
		}
		if gate.AllowUnscanned {
			seen.Verdict, seen.Reason = manifest.ScanPass, what+"; allowed by allow_unscanned"
		} else {
			seen.Verdict, seen.Reason = manifest.ScanFail, what+", and allow_unscanned is false"
		}
	default:
		judgeFindings(gate, failRank, approveRank, &seen)
	}
	return seen
}

func judgeFindings(gate manifest.ScanGate, failRank, approveRank int, seen *manifest.ScanPlan) {
	if failRank > 0 {
		if n, only := countAtOrAbove(seen.Counts, failRank); n > 0 {
			seen.Verdict = manifest.ScanFail
			seen.Reason = fmt.Sprintf("%s, at or above fail_on (%s)", findingsPhrase(n, only), gate.FailOn)
			return
		}
	}
	if approveRank > 0 {
		if n, _ := countAtOrAbove(seen.Counts, approveRank); n > 0 {
			seen.Verdict = manifest.ScanApprove
			seen.Reason = fmt.Sprintf("%s at or above approve_on (%s): an approval is needed", findingsPhrase(n, ""), gate.ApproveOn)
			return
		}
	}
	name := gate.FailOn
	if failRank == 0 || (approveRank > 0 && approveRank < failRank) {
		name = gate.ApproveOn
	}
	seen.Verdict, seen.Reason = manifest.ScanPass, "no finding at or above "+name
}

// countAtOrAbove counts the findings of a severity of at least rank, and says
// which severity they all are when there is only one.
func countAtOrAbove(counts map[string]int, rank int) (int, string) {
	total, only := 0, ""
	for severity, n := range counts {
		if n == 0 || spec.SeverityRank(severity) < rank {
			continue
		}
		total += n
		if only == "" {
			only = severity
		} else {
			only = "*"
		}
	}
	if only == "*" {
		only = ""
	}
	return total, only
}

func findingsPhrase(n int, severity string) string {
	noun := "findings"
	if n == 1 {
		noun = "finding"
	}
	if severity != "" {
		return fmt.Sprintf("%d %s %s", n, severity, noun)
	}
	return fmt.Sprintf("%d %s", n, noun)
}
