package ical

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func mustParseTime(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("parse %q: %v", value, err)
	}
	return parsed
}

func writeCalendar(t *testing.T, c Calendar) string {
	t.Helper()
	var buf bytes.Buffer
	if err := Write(&buf, c); err != nil {
		t.Fatalf("Write: %v", err)
	}
	return buf.String()
}

func calendarWith(stamp time.Time, events ...Event) Calendar {
	return Calendar{Name: "Yumdrake", Stamp: stamp, Events: events}
}

func TestWriteEmptyCalendar(t *testing.T) {
	stamp := mustParseTime(t, "2026-12-12T10:00:00Z")

	got := writeCalendar(t, calendarWith(stamp))

	want := strings.Join([]string{
		"BEGIN:VCALENDAR",
		"VERSION:2.0",
		"PRODID:-//Yumdrake//Calendar feed//EN",
		"CALSCALE:GREGORIAN",
		"METHOD:PUBLISH",
		"X-WR-CALNAME:Yumdrake",
		"REFRESH-INTERVAL;VALUE=DURATION:PT1H",
		"X-PUBLISHED-TTL:PT1H",
		"END:VCALENDAR",
	}, "\r\n") + "\r\n"
	if got != want {
		t.Errorf("empty calendar:\ngot:\n%q\nwant:\n%q", got, want)
	}
}

func TestWriteTimedEvent(t *testing.T) {
	event := Event{
		UID:         "freeze-1@yumdrake",
		Summary:     "Freeze: prod",
		Description: "Jobs: a,b; c\\d\nReason: release",
		URL:         "https://y.example/freezes",
		Start:       mustParseTime(t, "2026-12-12T09:30:00+02:00"),
		End:         mustParseTime(t, "2026-12-12T12:00:00Z"),
	}
	stamp := mustParseTime(t, "2026-12-12T10:00:00Z")

	got := writeCalendar(t, calendarWith(stamp, event))

	want := strings.Join([]string{
		"BEGIN:VEVENT",
		"UID:freeze-1@yumdrake",
		"DTSTAMP:20261212T100000Z",
		"DTSTART:20261212T073000Z",
		"DTEND:20261212T120000Z",
		"SUMMARY:Freeze: prod",
		"DESCRIPTION:Jobs: a\\,b\\; c\\\\d\\nReason: release",
		"URL:https://y.example/freezes",
		"END:VEVENT",
	}, "\r\n") + "\r\n"
	if !strings.Contains(got, want) {
		t.Errorf("timed event block missing.\ngot:\n%q\nwant block:\n%q", got, want)
	}
}

func TestWriteAllDayEvent(t *testing.T) {
	stamp := mustParseTime(t, "2026-12-12T10:00:00Z")
	tests := []struct {
		name      string
		start     string
		end       string
		wantStart string
		wantEnd   string
	}{
		{
			name:      "multi-day range",
			start:     "2026-12-14T00:00:00Z",
			end:       "2026-12-16T00:00:00Z",
			wantStart: "DTSTART;VALUE=DATE:20261214",
			wantEnd:   "DTEND;VALUE=DATE:20261216",
		},
		{
			name:      "end equal to start gets one day",
			start:     "2026-12-14T00:00:00Z",
			end:       "2026-12-14T00:00:00Z",
			wantStart: "DTSTART;VALUE=DATE:20261214",
			wantEnd:   "DTEND;VALUE=DATE:20261215",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			event := Event{
				UID:     "day-1@yumdrake",
				Summary: "Holiday",
				Start:   mustParseTime(t, tc.start),
				End:     mustParseTime(t, tc.end),
				AllDay:  true,
			}

			got := writeCalendar(t, calendarWith(stamp, event))

			if !strings.Contains(got, tc.wantStart+"\r\n") {
				t.Errorf("missing %q in:\n%q", tc.wantStart, got)
			}
			if !strings.Contains(got, tc.wantEnd+"\r\n") {
				t.Errorf("missing %q in:\n%q", tc.wantEnd, got)
			}
		})
	}
}

func TestWriteOmitsEmptyOptionalFields(t *testing.T) {
	event := Event{
		UID:     "freeze-2@yumdrake",
		Summary: "Freeze: staging",
		Start:   mustParseTime(t, "2026-12-12T09:00:00Z"),
		End:     mustParseTime(t, "2026-12-12T10:00:00Z"),
	}

	got := writeCalendar(t, calendarWith(mustParseTime(t, "2026-12-12T10:00:00Z"), event))

	for _, line := range []string{"DESCRIPTION:", "URL:"} {
		for _, physical := range strings.Split(got, "\r\n") {
			if strings.HasPrefix(physical, line) {
				t.Errorf("unexpected %q line: %q", line, physical)
			}
		}
	}
}

func TestEscapeText(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "comma semicolon backslash", in: `a,b;c\d`, want: `a\,b\;c\\d`},
		{name: "newline", in: "line1\nline2", want: `line1\nline2`},
		{name: "crlf", in: "a\r\nb", want: `a\nb`},
		{name: "lone cr", in: "a\rb", want: `a\nb`},
		{name: "control character dropped", in: "bell\x07", want: "bell"},
		{name: "tab kept", in: "tab\there", want: "tab\there"},
	}
	stamp := mustParseTime(t, "2026-12-12T10:00:00Z")
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			event := Event{
				UID:     "escape-1@yumdrake",
				Summary: tc.in,
				Start:   mustParseTime(t, "2026-12-12T09:00:00Z"),
				End:     mustParseTime(t, "2026-12-12T10:00:00Z"),
			}

			got := writeCalendar(t, calendarWith(stamp, event))

			want := "SUMMARY:" + tc.want + "\r\n"
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in:\n%q", want, got)
			}
		})
	}
}

func physicalLines(out string) []string {
	lines := strings.Split(out, "\r\n")
	return lines[:len(lines)-1]
}

func unfold(out string) string {
	return strings.ReplaceAll(out, "\r\n ", "")
}

func TestFoldLongLines(t *testing.T) {
	summary := strings.Repeat("x", 200)
	event := Event{
		UID:     "fold-1@yumdrake",
		Summary: summary,
		Start:   mustParseTime(t, "2026-12-12T09:00:00Z"),
		End:     mustParseTime(t, "2026-12-12T10:00:00Z"),
	}

	got := writeCalendar(t, calendarWith(mustParseTime(t, "2026-12-12T10:00:00Z"), event))

	for _, line := range physicalLines(got) {
		if len(line) > 75 {
			t.Errorf("physical line is %d octets, want <= 75: %q", len(line), line)
		}
		if strings.HasPrefix(line, " ") && (len(line) < 2 || line[1] == ' ') {
			t.Errorf("continuation must start with exactly one space: %q", line)
		}
	}
	if !strings.Contains(got, " ") {
		t.Fatalf("expected the 200-character summary to be folded, got:\n%q", got)
	}
	if !strings.Contains(unfold(got), "SUMMARY:"+summary+"\r\n") {
		t.Errorf("unfolding did not restore the summary:\n%q", unfold(got))
	}
}

func TestFoldNeverSplitsARune(t *testing.T) {
	summary := strings.Repeat("é", 100)
	event := Event{
		UID:     "fold-2@yumdrake",
		Summary: summary,
		Start:   mustParseTime(t, "2026-12-12T09:00:00Z"),
		End:     mustParseTime(t, "2026-12-12T10:00:00Z"),
	}

	got := writeCalendar(t, calendarWith(mustParseTime(t, "2026-12-12T10:00:00Z"), event))

	for _, line := range physicalLines(got) {
		if !utf8.ValidString(line) {
			t.Errorf("physical line is not valid UTF-8: %q", line)
		}
		if len(line) > 75 {
			t.Errorf("physical line is %d octets, want <= 75: %q", len(line), line)
		}
	}
	if !strings.Contains(unfold(got), "SUMMARY:"+summary+"\r\n") {
		t.Errorf("unfolding did not restore the summary:\n%q", unfold(got))
	}
}

func TestEveryLineEndsWithCRLF(t *testing.T) {
	stamp := mustParseTime(t, "2026-12-12T10:00:00Z")
	events := []Event{
		{
			UID:     "crlf-1@yumdrake",
			Summary: "First",
			Start:   mustParseTime(t, "2026-12-12T09:00:00Z"),
			End:     mustParseTime(t, "2026-12-12T10:00:00Z"),
		},
		{
			UID:     "crlf-2@yumdrake",
			Summary: "Second",
			Start:   mustParseTime(t, "2026-12-13T09:00:00Z"),
			End:     mustParseTime(t, "2026-12-13T10:00:00Z"),
		},
	}

	got := writeCalendar(t, calendarWith(stamp, events...))

	for i, b := range []byte(got) {
		if b == '\n' && (i == 0 || got[i-1] != '\r') {
			t.Fatalf("bare LF at byte %d in:\n%q", i, got)
		}
	}
	if !strings.HasSuffix(got, "END:VCALENDAR\r\n") {
		t.Errorf("document does not end with END:VCALENDAR CRLF: %q", got)
	}
}
