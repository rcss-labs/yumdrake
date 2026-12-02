package resumestate

import (
	"fmt"
	"strings"
)

// maxGroupSize is the largest min, max or desired a group record may hold, the
// limit of an asg-action set.
const maxGroupSize = 10000

// GroupRecord is what asg-action stop saves on an Auto Scaling group in the
// same yumdrake:resume tag: the sizes the group had and the run that recorded
// them.
type GroupRecord struct {
	Min     int32 `json:"min"`
	Max     int32 `json:"max"`
	Desired int32 `json:"desired"`
	RunID   int64 `json:"run_id"`
}

func validateGroup(r GroupRecord) error {
	switch {
	case r.Min < 0 || r.Max > maxGroupSize || r.Min > r.Desired || r.Desired > r.Max:
		return fmt.Errorf("%w: min %d, desired %d and max %d are out of range", ErrBadRecord, r.Min, r.Desired, r.Max)
	case r.RunID < 1:
		return fmt.Errorf("%w: run %d is out of range", ErrBadRecord, r.RunID)
	}
	return nil
}

// EncodeGroupRecord renders r as a tag value: min=1/max=4/desired=2/run=1042.
// A record DecodeGroupRecord would refuse is refused here too.
func EncodeGroupRecord(r GroupRecord) (string, error) {
	if err := validateGroup(r); err != nil {
		return "", err
	}
	return fmt.Sprintf("min=%d/max=%d/desired=%d/run=%d", r.Min, r.Max, r.Desired, r.RunID), nil
}

// DecodeGroupRecord parses a tag value strictly: the four fields in the order
// EncodeGroupRecord writes them, each once, numbers in plain decimal, at most
// 256 characters. Anything else is an error; it never guesses.
func DecodeGroupRecord(value string) (GroupRecord, error) {
	fail := func(format string, args ...any) (GroupRecord, error) {
		return GroupRecord{}, fmt.Errorf("%w: %s", ErrBadRecord, fmt.Sprintf(format, args...))
	}
	if value == "" || len(value) > maxTagValue {
		return fail("the value is empty or longer than %d characters", maxTagValue)
	}
	parts := strings.Split(value, "/")
	if len(parts) != 4 {
		return fail("expected 4 fields, found %d", len(parts))
	}
	var numbers [4]int64
	for i, name := range []string{"min", "max", "desired", "run"} {
		field, text, found := strings.Cut(parts[i], "=")
		switch {
		case !found:
			return fail("%q is not name=value", parts[i])
		case field != name:
			return fail("the fields must be min, max, desired and run, in that order")
		}
		number, err := decimal(text)
		if err != nil {
			return fail("%s: %v", name, err)
		}
		numbers[i] = number
	}
	for _, size := range numbers[:3] {
		if size > maxGroupSize {
			return fail("size %d is out of range", size)
		}
	}
	record := GroupRecord{Min: int32(numbers[0]), Max: int32(numbers[1]), Desired: int32(numbers[2]), RunID: numbers[3]} //nolint:gosec // sizes checked against maxGroupSize above
	if err := validateGroup(record); err != nil {
		return GroupRecord{}, err
	}
	return record, nil
}
