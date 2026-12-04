package api

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestSummarizeLegsListsAnAllowedFailureApartFromTheFailures(t *testing.T) {
	warm, deploy := int64(1), int64(2)
	legs := []store.Leg{
		{ID: 1, Kind: "step", StepID: &warm, Service: "s1", State: "failed", FailureShort: "no such alias"},
		{ID: 2, Kind: "step", StepID: &deploy, Service: "s1", State: "succeeded"},
		{ID: 3, Kind: "step", StepID: &warm, Service: "s2", State: "unknown"},
	}
	names := map[int64]string{warm: "warm", deploy: "deploy"}
	allowed := map[int64]bool{warm: true}
	summary := summarizeLegsAllowing(legs, names, nil, allowed)
	if len(summary.Failures) != 1 || summary.Failures[0].Service != "s2" || summary.Failures[0].State != "unknown" {
		t.Errorf("failures = %+v, want only the unknown leg: an unknown outcome is never allowed", summary.Failures)
	}
	if len(summary.AllowedFailures) != 1 || summary.AllowedFailures[0].Service != "s1" || summary.AllowedFailures[0].Step != "warm" || summary.AllowedFailures[0].Short != "no such alias" {
		t.Errorf("allowed failures = %+v", summary.AllowedFailures)
	}
	if summary.Counts["failed"] != 1 {
		t.Errorf("counts = %v: the leg is still a failed leg", summary.Counts)
	}
	if plain := summarizeLegs(legs, names, nil); plain.AllowedFailures == nil || len(plain.AllowedFailures) != 0 {
		t.Errorf("without allowed steps allowed_failures = %#v, want an empty list", plain.AllowedFailures)
	}
}

func TestServiceStripCountsAnAllowedFailureAsDone(t *testing.T) {
	warm, deploy := int64(1), int64(2)
	legs := []store.Leg{
		{ID: 1, Kind: "step", StepID: &warm, Service: "s1", State: "failed"},
		{ID: 2, Kind: "step", StepID: &deploy, Service: "s1", State: "succeeded"},
		{ID: 3, Kind: "step", StepID: &warm, Service: "s2", State: "failed"},
		{ID: 4, Kind: "step", StepID: &deploy, Service: "s2", State: "failed"},
	}
	strips := serviceStripsAllowing(legs, nil, map[int64]bool{warm: true})
	if len(strips) != 2 || strips[0].State != "succeeded" || strips[1].State != "failed" {
		t.Errorf("strips = %+v, want s1 succeeded (only an allowed step failed) and s2 failed", strips)
	}
}
