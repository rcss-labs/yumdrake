package api

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestSummarizeLegsKeepsFailureStepLegsOutOfTheCounts(t *testing.T) {
	deploy, cleanup := int64(1), int64(2)
	legs := []store.Leg{
		{ID: 1, Kind: "step", StepID: &deploy, Service: "s1", State: "failed"},
		{ID: 2, Kind: "step", StepID: &cleanup, Service: "s1", State: "failed"},
		{ID: 3, Kind: "step", StepID: &cleanup, Service: "s2", State: "pending"},
	}
	names := map[int64]string{deploy: "deploy", cleanup: "cleanup"}
	afterwards := map[int64]bool{cleanup: true}
	summary := summarizeLegs(legs, names, afterwards)
	if summary.Counts["failed"] != 1 || summary.Counts["pending"] != 0 {
		t.Errorf("counts = %v, want only the deploy leg", summary.Counts)
	}
	if len(summary.Failures) != 2 {
		t.Errorf("failures = %+v, want both failed legs listed", summary.Failures)
	}
	if strips := serviceStrips(legs, afterwards); len(strips) != 1 || strips[0].Service != "s1" || strips[0].State != "failed" {
		t.Errorf("strips = %+v, want only s1 from the deploy leg", strips)
	}
}

func TestAfterStepIDsCoverEveryPhaseButTheOrdinaryOne(t *testing.T) {
	steps := []store.RunStep{
		{ID: 1, Phase: store.PhaseRun}, {ID: 2, Phase: ""}, {ID: 3, Phase: store.PhaseOnFailure},
		{ID: 4, Phase: store.PhaseOnSuccess}, {ID: 5, Phase: store.PhaseAlways},
	}
	got := afterStepIDs(steps)
	for id, want := range map[int64]bool{1: false, 2: false, 3: true, 4: true, 5: true} {
		if got[id] != want {
			t.Errorf("step %d after the run = %v, want %v", id, got[id], want)
		}
	}
	if phaseOrRun("") != store.PhaseRun || phaseOrRun(store.PhaseAlways) != store.PhaseAlways {
		t.Error("phaseOrRun")
	}
}
