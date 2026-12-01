// Package resumestate is the saved state ecs-shutdown leaves on an ECS service and
// ecs-resume reads back: the yumdrake:resume tag and its strict codec, and the
// identity of the service's Application Auto Scaling target. It is pure (no I/O)
// and imported by both the executors and resolve, which cannot import each other.
package resumestate

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// ResumeTagKey is the tag on the ECS service that holds what ecs-shutdown
// recorded and ecs-resume puts back.
const ResumeTagKey = "yumdrake:resume"

// maxTagValue is the longest value ECS accepts for a tag.
const maxTagValue = 256

// maxCount bounds the numbers in a record; ECS cannot run more tasks than this.
const maxCount = 1_000_000

// Scaling is the Application Auto Scaling state of a service's scalable
// target that a shutdown lowers and a resume puts back.
type Scaling struct {
	Min int32 `json:"min"`
	Max int32 `json:"max"`
	// Suspended: dynamic scale-in, dynamic scale-out, scheduled scaling.
	SuspendedScaleIn  bool `json:"suspended_scale_in"`
	SuspendedScaleOut bool `json:"suspended_scale_out"`
	SuspendedSchedule bool `json:"suspended_scheduled"`
}

// IsShutDown reports whether the state is what a shutdown leaves: the minimum
// at 0 and every kind of scaling suspended.
func (s Scaling) IsShutDown() bool {
	return s.Min == 0 && s.SuspendedScaleIn && s.SuspendedScaleOut && s.SuspendedSchedule
}

// Record is what a shutdown saves on the service: the task count it had, its
// scaling when it has a scalable target, and the run that recorded it.
type Record struct {
	Count   int32    `json:"count"`
	Scaling *Scaling `json:"scaling,omitempty"`
	RunID   int64    `json:"run_id"`
}

// ErrBadRecord is wrapped by every error EncodeRecord and DecodeRecord return.
var ErrBadRecord = errors.New("the saved state is not a valid record")

// EncodeRecord renders r as a tag value: count=3/min=2/max=10/suspended=000/run=1042.
// min, max and suspended are present only when r has scaling; suspended is
// three digits (dynamic scale-in, dynamic scale-out, scheduled), 1 for
// suspended. The characters are digits, letters and "=" "/", all of which ECS
// tag values allow. A record DecodeRecord would refuse is refused here too.
func EncodeRecord(r Record) (string, error) {
	if err := validate(r); err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "count=%d", r.Count)
	if s := r.Scaling; s != nil {
		fmt.Fprintf(&b, "/min=%d/max=%d/suspended=%c%c%c", s.Min, s.Max, digit(s.SuspendedScaleIn), digit(s.SuspendedScaleOut), digit(s.SuspendedSchedule))
	}
	fmt.Fprintf(&b, "/run=%d", r.RunID)
	return b.String(), nil
}

func digit(on bool) byte {
	if on {
		return '1'
	}
	return '0'
}

func validate(r Record) error {
	switch {
	case r.Count < 1 || r.Count > maxCount:
		return fmt.Errorf("%w: count %d is out of range", ErrBadRecord, r.Count)
	case r.RunID < 1:
		return fmt.Errorf("%w: run %d is out of range", ErrBadRecord, r.RunID)
	case r.Scaling == nil:
		return nil
	case r.Scaling.Min < 0 || r.Scaling.Max < r.Scaling.Min || r.Scaling.Max > maxCount:
		return fmt.Errorf("%w: min %d and max %d are out of range", ErrBadRecord, r.Scaling.Min, r.Scaling.Max)
	}
	return nil
}

// DecodeRecord parses a tag value strictly: the fields in the order
// EncodeRecord writes them, each once, numbers in plain decimal. Anything else
// is an error; it never guesses.
func DecodeRecord(value string) (Record, error) {
	fail := func(format string, args ...any) (Record, error) {
		return Record{}, fmt.Errorf("%w: %s", ErrBadRecord, fmt.Sprintf(format, args...))
	}
	if value == "" || len(value) > maxTagValue {
		return fail("the value is empty or longer than %d characters", maxTagValue)
	}
	parts := strings.Split(value, "/")
	fields := make([]string, len(parts))
	values := make([]string, len(parts))
	for i, part := range parts {
		var found bool
		if fields[i], values[i], found = strings.Cut(part, "="); !found {
			return fail("%q is not name=value", part)
		}
	}
	withScaling := len(parts) == 5
	switch {
	case len(parts) != 2 && len(parts) != 5:
		return fail("expected 2 or 5 fields, found %d", len(parts))
	case fields[0] != "count" || fields[len(parts)-1] != "run":
		return fail("the first field must be count and the last run")
	case withScaling && (fields[1] != "min" || fields[2] != "max" || fields[3] != "suspended"):
		return fail("the scaling fields must be min, max and suspended, in that order")
	}

	var r Record
	var err error
	count, err := decimal(values[0])
	if err != nil {
		return fail("count: %v", err)
	}
	r.Count = int32(min(count, maxCount+1)) //nolint:gosec // clamped to maxCount+1, which fits; validate refuses it
	if r.RunID, err = decimal(values[len(parts)-1]); err != nil {
		return fail("run: %v", err)
	}
	if withScaling {
		lo, err := decimal(values[1])
		if err != nil {
			return fail("min: %v", err)
		}
		hi, err := decimal(values[2])
		if err != nil {
			return fail("max: %v", err)
		}
		s := &Scaling{Min: int32(min(lo, maxCount+1)), Max: int32(min(hi, maxCount+1))} //nolint:gosec // clamped like count
		flags := values[3]
		if len(flags) != 3 || strings.Trim(flags, "01") != "" {
			return fail("suspended must be three digits, each 0 or 1")
		}
		s.SuspendedScaleIn, s.SuspendedScaleOut, s.SuspendedSchedule = flags[0] == '1', flags[1] == '1', flags[2] == '1'
		r.Scaling = s
	}
	if err := validate(r); err != nil {
		return Record{}, err
	}
	return r, nil
}

// decimal parses a non-negative integer written without sign, spaces or
// leading zeros.
func decimal(s string) (int64, error) {
	if s == "" || (len(s) > 1 && s[0] == '0') || strings.Trim(s, "0123456789") != "" {
		return 0, fmt.Errorf("%q is not a plain number", s)
	}
	if len(s) > 15 {
		return 0, fmt.Errorf("%q is too long", s)
	}
	return strconv.ParseInt(s, 10, 64)
}
