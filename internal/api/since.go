package api

import (
	"fmt"
	"strconv"
	"time"
)

// maxSinceSpan bounds the number in a span such as "7d".
const maxSinceSpan = 10000

// parseSince reads the since= filter of a list: an RFC 3339 time, or a span
// back from now written <n>m, <n>h or <n>d with n from 1 to 10000.
func parseSince(raw string, now time.Time) (time.Time, error) {
	if raw == "" {
		return time.Time{}, fmt.Errorf("since is empty")
	}
	if at, err := time.Parse(time.RFC3339, raw); err == nil {
		return at, nil
	}
	unit := raw[len(raw)-1]
	var step time.Duration
	switch unit {
	case 'm':
		step = time.Minute
	case 'h':
		step = time.Hour
	case 'd':
		step = 24 * time.Hour
	default:
		return time.Time{}, fmt.Errorf("since %q is neither an RFC 3339 time nor a span such as 7d, 12h or 90m", raw)
	}
	n, err := strconv.Atoi(raw[:len(raw)-1])
	if err != nil || n < 1 || n > maxSinceSpan {
		return time.Time{}, fmt.Errorf("since %q: the number must be a whole number from 1 to %d", raw, maxSinceSpan)
	}
	return now.Add(-time.Duration(n) * step), nil
}
