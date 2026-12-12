// Package ical writes iCalendar (RFC 5545) documents: the calendar feed that
// Google Calendar, Outlook and other clients subscribe to. It knows only the
// few properties the feed uses.
package ical

import (
	"errors"
	"io"
	"time"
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
	_, _ = w, c
	return errors.New("ical.Write: not implemented")
}
