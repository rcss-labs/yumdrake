package tools

import (
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

func TestClip(t *testing.T) {
	exact := strings.Repeat("a", 400)
	if got := Clip(exact, 400); got != exact {
		t.Errorf("text at the limit changed: %q", got)
	}
	got := Clip(strings.Repeat("a", 450), 400)
	want := strings.Repeat("a", 400) + "… (clipped, 50 more characters)"
	if got != want {
		t.Errorf("Clip(450 chars, 400) = %q, want %q", got, want)
	}
}

func TestCapList(t *testing.T) {
	kept, note := CapList([]int{1, 2, 3}, 5)
	if len(kept) != 3 || note != "" {
		t.Errorf("3 of limit 5: kept %v, note %q", kept, note)
	}
	kept, note = CapList([]int{1, 2, 3, 4, 5, 6, 7}, 5)
	if len(kept) != 5 || note != "showing 5 of 7" {
		t.Errorf("7 of limit 5: kept %v, note %q", kept, note)
	}
}

func TestParseHandle(t *testing.T) {
	valid := []struct {
		handle string
		want   wire.Cite
	}{
		{"log:4812:3:77", wire.Cite{Handle: "log:4812:3:77", Kind: "log", RunID: 4812, LegID: 3, Seq: 77}},
		{"cfg:4812:billing:billing.env:PAYMENT_WEBHOOK_SECRET", wire.Cite{Handle: "cfg:4812:billing:billing.env:PAYMENT_WEBHOOK_SECRET", Kind: "config", RunID: 4812, Service: "billing", File: "billing.env", Key: "PAYMENT_WEBHOOK_SECRET"}},
		{"doc:pass-a-value-from-one-step-to-the-next#outputs", wire.Cite{Handle: "doc:pass-a-value-from-one-step-to-the-next#outputs", Kind: "doc", Guide: "pass-a-value-from-one-step-to-the-next", Heading: "outputs"}},
		{"run:12", wire.Cite{Handle: "run:12", Kind: "run", RunID: 12}},
		{"audit:9", wire.Cite{Handle: "audit:9", Kind: "audit", AuditID: 9}},
		{"job:5", wire.Cite{Handle: "job:5", Kind: "job", JobID: 5}},
	}
	for _, c := range valid {
		got, ok := ParseHandle(c.handle)
		if !ok || !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseHandle(%q) = %+v, %v; want %+v, true", c.handle, got, ok, c.want)
		}
	}
	for _, handle := range []string{"log:x:3:77", "nope:1", ""} {
		if _, ok := ParseHandle(handle); ok {
			t.Errorf("ParseHandle(%q) accepted a bad handle", handle)
		}
	}
}

func TestHandleBuildersRoundTrip(t *testing.T) {
	for _, handle := range []string{
		LogHandle(4812, 3, 77),
		ConfigHandle(4812, "billing", "billing.env", "KEY"),
		DocHandle("guide", "heading"),
		RunHandle(1), AuditHandle(2), JobHandle(3),
	} {
		got, ok := ParseHandle(handle)
		if !ok || got.Handle != handle {
			t.Errorf("handle %q did not round-trip: %+v, %v", handle, got, ok)
		}
	}
}
