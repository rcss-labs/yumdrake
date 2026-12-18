package terraducktel

import (
	"strings"
	"testing"

	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
	"github.com/rcss-labs/yumdrake/internal/terraducktel/tdtfake"
)

func TestSummaryLogsCountsCappedAddressesChecksAndLink(t *testing.T) {
	f := newFixture(t, false)
	f.srv.NextRun(tdtfake.Script{Graph: graph(60, 0, 0), Steps: []tdt.RunStep{
		{Position: 1, Name: "Checkov Security Scan", Status: "failed"},
		{Position: 2, Name: "Initialize", Status: "success"},
	}})
	out := f.run()
	f.want(out, "succeeded")
	log := f.log()
	if !strings.Contains(log, "Plan: 60 to add, 0 to change, 0 to destroy.") || !strings.Contains(log, "and 10 more") {
		t.Errorf("log:\n%s", log)
	}
	if got := strings.Count(log, "create aws_thing."); got != shownChanges {
		t.Errorf("addresses shown = %d, want %d", got, shownChanges)
	}
	if !strings.Contains(log, "Checkov Security Scan: failed") || strings.Contains(log, "Initialize") {
		t.Errorf("checks:\n%s", log)
	}
	if !strings.Contains(log, "/runs/run-1") {
		t.Error("no link")
	}
	if n := len(resultOf(t, out).Changes); n != 60 {
		t.Errorf("stored changes = %d", n)
	}
}

func TestFirstLineIsCutAtTwoHundredCharacters(t *testing.T) {
	got := firstLine(strings.Repeat("é", 300) + "\nnext")
	if n := len([]rune(got)); n != maxCheckDetail+1 || strings.Contains(got, "next") {
		t.Errorf("len %d: %q", n, got)
	}
	if firstLine("  one \ntwo") != "one" {
		t.Error("first line not trimmed")
	}
}
