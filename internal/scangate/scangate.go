// Package scangate reads a scan gate's findings from every source it names
// and merges them into one manifest.ScanPlan. The verdict is not decided
// here: callers pass the merge to ecrscan.Judge.
package scangate

import (
	"context"
	"errors"
	"fmt"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrscan"
	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// Reader reads what one source says about an image (or each image of a list).
type Reader func(ctx context.Context, image ecrimage.Image) (manifest.ScanPlan, error)

// Readers holds a Reader per source; nil means the source cannot be read here.
type Readers struct{ ECR, Snyk Reader }

// ErrNoReader says a gate names a source that cannot be read here. It is
// wrapped with the source's name.
var ErrNoReader = errors.New("no reader for the scan source")

// Part is what one source said.
type Part struct {
	Source string
	Plan   manifest.ScanPlan
}

// Read reads gate.SourcesOrDefault() in order and merges the answers. An
// error is returned as "<source>: <err>"; a source without a reader wraps
// ErrNoReader.
func Read(ctx context.Context, gate manifest.ScanGate, readers Readers, image ecrimage.Image) (manifest.ScanPlan, error) {
	var parts []Part
	for _, source := range gate.SourcesOrDefault() {
		var read Reader
		switch source {
		case manifest.ScanSourceECR:
			read = readers.ECR
		case manifest.ScanSourceSnyk:
			read = readers.Snyk
		}
		if read == nil {
			return manifest.ScanPlan{}, fmt.Errorf("%s: %w", source, ErrNoReader)
		}
		plan, err := read(ctx, image)
		if err != nil {
			return manifest.ScanPlan{}, fmt.Errorf("%s: %w", source, err)
		}
		parts = append(parts, Part{Source: source, Plan: plan})
	}
	return Merge(parts), nil
}

var statusWorse = map[string]int{manifest.ScanComplete: 0, manifest.ScanPending: 1, manifest.ScanUnscanned: 2}

// Merge combines the parts: Sources lists each part's own status, reason and
// counts; the worst status wins and brings its reason (prefixed with its
// source when there are several parts); counts add up; findings are
// concatenated with their source set ("ecr" when a part's findings have none),
// sorted and cut to manifest.MaxScanFindings.
func Merge(parts []Part) manifest.ScanPlan {
	merged := manifest.ScanPlan{Status: manifest.ScanComplete, Counts: map[string]int{}}
	var all []manifest.ScanFinding
	worst := -1
	for i, part := range parts {
		merged.Sources = append(merged.Sources, manifest.ScanSourceSeen{
			Source: part.Source, Status: part.Plan.Status, Reason: part.Plan.Reason, Counts: part.Plan.Counts,
		})
		if i == 0 || statusWorse[part.Plan.Status] > statusWorse[merged.Status] {
			worst = i
			merged.Status = part.Plan.Status
		}
		for severity, n := range part.Plan.Counts {
			merged.Counts[severity] += n
		}
		for _, f := range part.Plan.Findings {
			if f.Source == "" {
				f.Source = manifest.ScanSourceECR
			}
			all = append(all, f)
		}
		merged.Truncated += part.Plan.Truncated
	}
	if worst >= 0 {
		merged.Reason = parts[worst].Plan.Reason
		if len(parts) > 1 && merged.Reason != "" {
			merged.Reason = parts[worst].Source + ": " + merged.Reason
		}
	}
	var cut int
	merged.Findings, cut = ecrscan.SortAndCut(all)
	merged.Truncated += cut
	return merged
}
