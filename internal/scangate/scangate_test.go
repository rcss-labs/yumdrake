package scangate

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/manifest"
)

func fixed(plan manifest.ScanPlan) Reader {
	return func(context.Context, ecrimage.Image) (manifest.ScanPlan, error) { return plan, nil }
}

func TestMergeWorstStatusAndCounts(t *testing.T) {
	merged := Merge([]Part{
		{Source: "ecr", Plan: manifest.ScanPlan{Status: manifest.ScanComplete, Counts: map[string]int{"high": 1, "low": 2}}},
		{Source: "snyk", Plan: manifest.ScanPlan{Status: manifest.ScanPending, Reason: "Snyk has not seen image x"}},
		{Source: "extra", Plan: manifest.ScanPlan{Status: manifest.ScanComplete, Counts: map[string]int{"high": 3}}},
	})
	if merged.Status != manifest.ScanPending || merged.Reason != "snyk: Snyk has not seen image x" {
		t.Fatalf("got %q %q", merged.Status, merged.Reason)
	}
	if merged.Counts["high"] != 4 || merged.Counts["low"] != 2 {
		t.Fatalf("counts %v", merged.Counts)
	}
	merged = Merge([]Part{
		{Source: "ecr", Plan: manifest.ScanPlan{Status: manifest.ScanPending}},
		{Source: "snyk", Plan: manifest.ScanPlan{Status: manifest.ScanUnscanned, Reason: "bad"}},
	})
	if merged.Status != manifest.ScanUnscanned || merged.Reason != "snyk: bad" {
		t.Fatalf("unscanned must beat pending: %+v", merged)
	}
	wantSources := []manifest.ScanSourceSeen{{Source: "ecr", Status: manifest.ScanPending}, {Source: "snyk", Status: manifest.ScanUnscanned, Reason: "bad", Counts: map[string]int{}}}
	if len(merged.Sources) != 2 || merged.Sources[0].Source != "ecr" || merged.Sources[1].Reason != "bad" {
		t.Fatalf("sources %+v, want like %+v", merged.Sources, wantSources)
	}
}

func TestMergeTagsSources(t *testing.T) {
	var many []manifest.ScanFinding
	for i := 0; i < manifest.MaxScanFindings; i++ {
		many = append(many, manifest.ScanFinding{Source: "snyk", CVE: "CVE-" + string(rune('A'+i%26)) + strings.Repeat("x", i), Severity: "low"})
	}
	merged := Merge([]Part{
		{Source: "ecr", Plan: manifest.ScanPlan{Status: manifest.ScanComplete, Truncated: 5, Findings: []manifest.ScanFinding{
			{CVE: "CVE-2", Severity: "high"}, {CVE: "CVE-1", Severity: "critical"}}}},
		{Source: "snyk", Plan: manifest.ScanPlan{Status: manifest.ScanComplete, Findings: many}},
	})
	if got := merged.Findings[0]; got.CVE != "CVE-1" || got.Source != "ecr" {
		t.Fatalf("first %+v", got)
	}
	if merged.Findings[1].CVE != "CVE-2" || merged.Findings[1].Source != "ecr" {
		t.Fatalf("second %+v", merged.Findings[1])
	}
	if len(merged.Findings) != manifest.MaxScanFindings || merged.Truncated != 5+2 {
		t.Fatalf("len %d truncated %d", len(merged.Findings), merged.Truncated)
	}

	// One ECR part: the same as the part, plus Sources and the Source tags.
	part := manifest.ScanPlan{Status: manifest.ScanComplete, Counts: map[string]int{"high": 1},
		Findings: []manifest.ScanFinding{{CVE: "CVE-1", Severity: "high"}}}
	one := Merge([]Part{{Source: "ecr", Plan: part}})
	if one.Reason != "" || !reflect.DeepEqual(one.Counts, part.Counts) || one.Status != part.Status ||
		one.Findings[0].Source != "ecr" || len(one.Sources) != 1 || one.Sources[0].Counts["high"] != 1 {
		t.Fatalf("got %+v", one)
	}
}

func TestReadRefusesMissingReader(t *testing.T) {
	gate := manifest.ScanGate{Sources: []string{manifest.ScanSourceECR, manifest.ScanSourceSnyk}}
	_, err := Read(context.Background(), gate, Readers{ECR: fixed(manifest.ScanPlan{Status: manifest.ScanComplete})}, ecrimage.Image{})
	if !errors.Is(err, ErrNoReader) || !strings.Contains(err.Error(), "snyk") {
		t.Fatalf("got %v", err)
	}
}

func TestReadDefaultsToECR(t *testing.T) {
	plan, err := Read(context.Background(), manifest.ScanGate{}, Readers{ECR: fixed(manifest.ScanPlan{Status: manifest.ScanComplete, Counts: map[string]int{"low": 1},
		Findings: []manifest.ScanFinding{{CVE: "CVE-1", Severity: "low"}}})}, ecrimage.Image{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Sources) != 1 || plan.Sources[0].Source != "ecr" || plan.Findings[0].Source != "ecr" || plan.Counts["low"] != 1 {
		t.Fatalf("got %+v", plan)
	}
	boom := errors.New("boom")
	_, err = Read(context.Background(), manifest.ScanGate{}, Readers{ECR: func(context.Context, ecrimage.Image) (manifest.ScanPlan, error) { return manifest.ScanPlan{}, boom }}, ecrimage.Image{})
	if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "ecr: ") {
		t.Fatalf("got %v", err)
	}
}
