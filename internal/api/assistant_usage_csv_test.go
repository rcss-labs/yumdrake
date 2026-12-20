package api

import (
	"bytes"
	"encoding/csv"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestWriteActivityCSVMarksAnIncompleteExport(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	rows := []store.AssistantActivityRow{
		{RequestID: "r1", UserID: 1, Name: "Ann", Email: "ann@example.test", StartedAt: at, Task: "ask", Outcome: "done"},
		{RequestID: "r2", UserID: 2, Name: "Deleted user #2", StartedAt: at, Task: "ask", Outcome: "error"},
	}
	each := func(failAfter int) func(func(store.AssistantActivityRow) error) error {
		return func(fn func(store.AssistantActivityRow) error) error {
			for i, row := range rows {
				if i == failAfter {
					return errors.New("database went away")
				}
				if err := fn(row); err != nil {
					return err
				}
			}
			return nil
		}
	}

	var whole bytes.Buffer
	if err := writeActivityCSV(&whole, each(-1)); err != nil {
		t.Fatalf("writeActivityCSV: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(whole.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "Ann,ann@example.test") || strings.Contains(whole.String(), "export incomplete") {
		t.Fatalf("complete export = %q; want header and 2 rows, the email from the row, no marker", whole.String())
	}

	var cut bytes.Buffer
	err := writeActivityCSV(&cut, each(1))
	if err == nil {
		t.Fatalf("a failing source returned no error")
	}
	lines = strings.Split(strings.TrimSpace(cut.String()), "\n")
	if len(lines) != 3 || lines[2] != "# export incomplete" {
		t.Fatalf("cut export = %q; want header, 1 row and the line \"# export incomplete\"", cut.String())
	}
}

func TestActivityCSVCarriesModelAndFeedback(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	rows := []store.AssistantActivityRow{
		{RequestID: "r1", Name: "Ann", StartedAt: at, Task: "ask", Model: "model-a", Feedback: 1, Outcome: "done"},
		{RequestID: "r2", Name: "Bob", StartedAt: at, Task: "ask", Model: "model-b", Feedback: -1, Outcome: "done"},
		{RequestID: "r3", Name: "Cy", StartedAt: at, Task: "ask", Model: "model-c", Outcome: "done"},
	}
	var out bytes.Buffer
	err := writeActivityCSV(&out, func(fn func(store.AssistantActivityRow) error) error {
		for _, row := range rows {
			if err := fn(row); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("writeActivityCSV: %v", err)
	}
	records, err := csv.NewReader(&out).ReadAll()
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	header := records[0]
	if got := header[len(header)-2:]; got[0] != "model" || got[1] != "feedback" {
		t.Fatalf("header ends %v; want model, feedback", got)
	}
	for i, want := range [][2]string{{"model-a", "helpful"}, {"model-b", "not_helpful"}, {"model-c", ""}} {
		row := records[i+1]
		if got := [2]string{row[len(row)-2], row[len(row)-1]}; got != want {
			t.Errorf("row %d ends %v; want %v", i+1, got, want)
		}
	}
}
