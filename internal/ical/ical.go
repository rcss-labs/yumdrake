// Package ical writes iCalendar (RFC 5545) documents: the calendar feed that
// Google Calendar, Outlook and other clients subscribe to. It knows only the
// few properties the feed uses.
package ical

import (
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxLineOctets         = 75
	maxContinuationOctets = 74
	utcDateTimeLayout     = "20060102T150405Z"
	utcDateLayout         = "20060102"
)

// ProdID is the PRODID of every calendar this package writes.
const ProdID = "-//Yumdrake//Calendar feed//EN"

// Event is one VEVENT.
type Event struct {
	// UID is stable for the same item across fetches, so clients update an
	// event instead of adding a copy.
	UID         string
	Summary     string
	Description string // omitted when empty
	URL         string // omitted when empty; written as it is (a URI, not text)
	// Start and End bound the event. When AllDay is set they are written as
	// dates (VALUE=DATE) of their UTC day, End exclusive; otherwise as UTC
	// date-times.
	Start, End time.Time
	AllDay     bool
}

// Calendar is one VCALENDAR.
type Calendar struct {
	// Name is the calendar's display name (X-WR-CALNAME).
	Name string
	// Stamp is the DTSTAMP of every event: when the document was made.
	Stamp  time.Time
	Events []Event
}

// Write writes c to w as an RFC 5545 document: CRLF line endings, lines folded
// at 75 octets, text values escaped.
func Write(w io.Writer, c Calendar) error {
	var doc strings.Builder
	writeLine := func(content string) {
		doc.WriteString(fold(content))
		doc.WriteString("\r\n")
	}

	writeLine("BEGIN:VCALENDAR")
	writeLine("VERSION:2.0")
	writeLine("PRODID:" + ProdID)
	writeLine("CALSCALE:GREGORIAN")
	writeLine("METHOD:PUBLISH")
	writeLine("X-WR-CALNAME:" + escapeText(c.Name))
	writeLine("REFRESH-INTERVAL;VALUE=DURATION:PT1H")
	writeLine("X-PUBLISHED-TTL:PT1H")

	stamp := c.Stamp.UTC().Format(utcDateTimeLayout)
	for _, e := range c.Events {
		writeLine("BEGIN:VEVENT")
		writeLine("UID:" + escapeText(e.UID))
		writeLine("DTSTAMP:" + stamp)
		if e.AllDay {
			startDay := utcDay(e.Start)
			endDay := utcDay(e.End)
			if !endDay.After(startDay) {
				endDay = startDay.AddDate(0, 0, 1)
			}
			writeLine("DTSTART;VALUE=DATE:" + startDay.Format(utcDateLayout))
			writeLine("DTEND;VALUE=DATE:" + endDay.Format(utcDateLayout))
		} else {
			writeLine("DTSTART:" + e.Start.UTC().Format(utcDateTimeLayout))
			writeLine("DTEND:" + e.End.UTC().Format(utcDateTimeLayout))
		}
		writeLine("SUMMARY:" + escapeText(e.Summary))
		if e.Description != "" {
			writeLine("DESCRIPTION:" + escapeText(e.Description))
		}
		if e.URL != "" {
			writeLine("URL:" + stripControls(e.URL))
		}
		writeLine("END:VEVENT")
	}
	writeLine("END:VCALENDAR")

	if _, err := io.WriteString(w, doc.String()); err != nil {
		return fmt.Errorf("ical: %w", err)
	}
	return nil
}

// utcDay returns the UTC calendar day of t at midnight UTC.
func utcDay(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
}

// escapeText escapes a TEXT value: backslash, semicolon and comma get a
// backslash, line breaks become the two characters \n, and other control
// characters (except tab) are dropped.
func escapeText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			b.WriteString(`\\`)
		case ';':
			b.WriteString(`\;`)
		case ',':
			b.WriteString(`\,`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			b.WriteString(`\n`)
		case '\t':
			b.WriteByte(c)
		default:
			if isControl(c) {
				continue
			}
			b.WriteByte(c)
		}
	}
	return b.String()
}

// stripControls removes every control character, tab included, from s.
func stripControls(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if !isControl(s[i]) && s[i] != '\t' {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func isControl(c byte) bool {
	return c < 0x20 || c == 0x7f
}

// fold splits a content line longer than 75 octets into physical lines: the
// first has at most 75 octets, each continuation is a space and at most 74
// octets. Cuts never fall inside a multi-byte UTF-8 character.
func fold(line string) string {
	if len(line) <= maxLineOctets {
		return line
	}
	var b strings.Builder
	limit := maxLineOctets
	for len(line) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		if cut == 0 {
			// Invalid UTF-8 with no rune start in reach: cut at the limit so the loop ends.
			cut = limit
		}
		b.WriteString(line[:cut])
		b.WriteString("\r\n ")
		line = line[cut:]
		limit = maxContinuationOctets
	}
	b.WriteString(line)
	return b.String()
}
