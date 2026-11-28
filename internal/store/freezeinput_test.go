package store

import (
	"strings"
	"testing"
	"time"
)

func TestFreezesInputKeepsWhatResolveNeedsAndNoUserIds(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	input := FreezesInput([]Freeze{{ID: 7, Label: "prod", Reason: "release freeze", CreatedBy: 424242, ExpiresAt: until}})

	if strings.Contains(string(input), "424242") {
		t.Errorf("the input holds a user id: %s", input)
	}
	got, err := FreezesFromInput(input)
	if err != nil || len(got) != 1 {
		t.Fatalf("FreezesFromInput = %+v, %v; want one freeze", got, err)
	}
	if got[0].Label != "prod" || got[0].Reason != "release freeze" || !got[0].ExpiresAt.Equal(until) {
		t.Errorf("freeze = %+v, want label, reason and end kept", got[0])
	}
	if reason := FrozenReason(Run{Label: "prod"}, got); reason != "release freeze, until 2026-12-01 09:00 UTC" {
		t.Errorf("FrozenReason = %q", reason)
	}
}

func TestFreezesFromInputWithoutTheFieldMeansNone(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"", "null", "{}"} {
		got, err := FreezesFromInput([]byte(input))
		if err != nil || len(got) != 0 {
			t.Errorf("FreezesFromInput(%q) = %+v, %v; want none", input, got, err)
		}
	}
	if _, err := FreezesFromInput([]byte("{bad")); err == nil {
		t.Error("a malformed input was accepted")
	}
}
