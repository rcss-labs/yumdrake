package digest

import (
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// DueAt returns the latest moment in (max(now-CatchUp, d.UpdatedAt), now] at
// which d's digest is due; false when there is none or d is disabled.
func DueAt(d store.TeamDigest, now time.Time) (time.Time, bool) {
	return time.Time{}, false
}

// NextAt returns the first moment after now at which d's digest is due; false
// when d is disabled or its timing cannot fire.
func NextAt(d store.TeamDigest, now time.Time) (time.Time, bool) {
	return time.Time{}, false
}
