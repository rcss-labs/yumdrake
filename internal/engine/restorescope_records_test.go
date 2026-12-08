package engine

import (
	"reflect"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

func weightOf(id string, weight int64) manifest.Route53Record {
	return manifest.Route53Record{SetIdentifier: id, Weight: &weight, Values: []string{"192.0.2.1"}}
}

func weightChange(id string, from, to int64) manifest.RecordChange {
	return manifest.RecordChange{Before: weightOf(id, from), After: weightOf(id, to)}
}

func recordSource(step, name string, changes ...manifest.RecordChange) RecordSource {
	return RecordSource{Step: step, Use: "route53-record", Change: manifest.RecordChangeIntent{
		Zone: "Z123", Account: "111111111111", Name: name, Type: "A", Mode: "weights", Changes: changes,
	}}
}

func TestRecordRestoresOfOneStepSwapsBeforeAndAfter(t *testing.T) {
	got := RecordRestores([]RecordSource{recordSource("shift", "www.example.com", weightChange("blue", 100, 0), weightChange("green", 0, 100))})
	want := []RecordRestore{{
		FirstStep: "shift", Zone: "Z123", Account: "111111111111", Name: "www.example.com", Type: "A", Mode: "weights",
		// Before: what the run left (expected now); After: what it is put back to.
		Changes: []manifest.RecordChange{
			{Before: weightOf("blue", 0), After: weightOf("blue", 100)},
			{Before: weightOf("green", 100), After: weightOf("green", 0)},
		},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestRecordRestoresOfChainedStepsKeepFirstBeforeAndLastAfter(t *testing.T) {
	got := RecordRestores([]RecordSource{
		recordSource("ten", "www.example.com", weightChange("blue", 100, 90), weightChange("green", 0, 10)),
		recordSource("half", "www.example.com", weightChange("blue", 90, 50), weightChange("green", 10, 50)),
		recordSource("all", "www.example.com", weightChange("blue", 50, 0), weightChange("green", 50, 100)),
	})
	if len(got) != 1 {
		t.Fatalf("got %d restores, want 1: %+v", len(got), got)
	}
	if got[0].FirstStep != "ten" {
		t.Errorf("first step %q, want ten", got[0].FirstStep)
	}
	want := []manifest.RecordChange{
		{Before: weightOf("blue", 0), After: weightOf("blue", 100)},
		{Before: weightOf("green", 100), After: weightOf("green", 0)},
	}
	if !reflect.DeepEqual(got[0].Changes, want) {
		t.Errorf("changes %+v\nwant %+v", got[0].Changes, want)
	}
}

func TestRecordRestoresKeepsASetIdentifierOnlyLaterStepsChanged(t *testing.T) {
	got := RecordRestores([]RecordSource{
		recordSource("one", "www.example.com", weightChange("blue", 100, 90)),
		recordSource("two", "www.example.com", weightChange("blue", 90, 80), weightChange("green", 0, 20)),
	})
	want := []manifest.RecordChange{
		{Before: weightOf("blue", 80), After: weightOf("blue", 100)},
		{Before: weightOf("green", 20), After: weightOf("green", 0)},
	}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Changes, want) {
		t.Errorf("got %+v\nwant changes %+v", got, want)
	}
}

func TestRecordRestoresOfTwoRecordsAreSeparateAndSortedByFirstStep(t *testing.T) {
	got := RecordRestores([]RecordSource{
		recordSource("b-step", "api.example.com", weightChange("blue", 100, 0)),
		recordSource("a-step", "www.example.com", weightChange("blue", 100, 0)),
		recordSource("c-step", "api.example.com", weightChange("blue", 0, 50)),
	})
	if len(got) != 2 {
		t.Fatalf("got %d restores, want 2: %+v", len(got), got)
	}
	if got[0].FirstStep != "a-step" || got[0].Name != "www.example.com" || got[1].FirstStep != "b-step" || got[1].Name != "api.example.com" {
		t.Errorf("order or names wrong: %+v", got)
	}
	if want := weightOf("blue", 50); !reflect.DeepEqual(got[1].Changes[0].Before, want) {
		t.Errorf("api before %+v, want %+v", got[1].Changes[0].Before, want)
	}
	if want := weightOf("blue", 100); !reflect.DeepEqual(got[1].Changes[0].After, want) {
		t.Errorf("api after %+v, want %+v", got[1].Changes[0].After, want)
	}
}

func TestRecordRestoresTreatsAnotherTypeOrAccountAsAnotherRecord(t *testing.T) {
	aaaa := recordSource("v6", "www.example.com", weightChange("blue", 1, 2))
	aaaa.Change.Type = "AAAA"
	other := recordSource("other", "www.example.com", weightChange("blue", 1, 2))
	other.Change.Account = "222222222222"
	got := RecordRestores([]RecordSource{recordSource("v4", "www.example.com", weightChange("blue", 1, 2)), aaaa, other})
	if len(got) != 3 {
		t.Errorf("got %d restores, want 3: %+v", len(got), got)
	}
}

func TestRecordRestoresNamesAreNormalised(t *testing.T) {
	got := RecordRestores([]RecordSource{
		recordSource("one", "WWW.Example.com.", weightChange("blue", 100, 90)),
		recordSource("two", "www.example.com", weightChange("blue", 90, 80)),
	})
	if len(got) != 1 {
		t.Errorf("same record under two spellings gave %d restores: %+v", len(got), got)
	}
}

func TestRestoreRoute53RecordStepName(t *testing.T) {
	if got := RestoreRoute53RecordStepName("shift"); got != "restore-route53-record-shift" {
		t.Errorf("got %q", got)
	}
}
