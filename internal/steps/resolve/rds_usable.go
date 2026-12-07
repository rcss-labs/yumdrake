package resolve

import (
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// DatabaseUnusable says why an rds-action with do cannot act on db in its
// current state and never will without a person's help, "" when it can (now or
// once a passing state such as backing-up is over). The plan fails its
// "databases usable" check with this text, and the executor checks it again
// before any call, so both refuse the same states.
func DatabaseUnusable(do string, db manifest.PinnedDatabase) string {
	state := db.State
	if state == "failed" || state == "storage-full" ||
		strings.HasPrefix(state, "incompatible-") ||
		strings.HasPrefix(state, "inaccessible-encryption-credentials") {
		return db.ID + " is " + state
	}
	if state == "stopped" || state == "stopping" {
		switch do {
		case "reboot":
			return db.ID + " is " + state + ", not available: nothing was rebooted"
		case "snapshot":
			return db.ID + " is " + state + ", not available: no snapshot was taken"
		}
	}
	return ""
}
