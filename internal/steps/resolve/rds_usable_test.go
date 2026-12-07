package resolve

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

func TestDatabaseUnusableNamesStatesThatNeverBecomeRight(t *testing.T) {
	cases := []struct {
		do, state, want string
	}{
		{"stop", "available", ""},
		{"stop", "backing-up", ""},
		{"start", "stopping", ""},
		{"start", "stopped", ""},
		{"reboot", "available", ""},
		{"reboot", "stopped", "orders-db is stopped, not available: nothing was rebooted"},
		{"reboot", "stopping", "orders-db is stopping, not available: nothing was rebooted"},
		{"snapshot", "stopped", "orders-db is stopped, not available: no snapshot was taken"},
		{"snapshot", "stopping", "orders-db is stopping, not available: no snapshot was taken"},
		{"stop", "failed", "orders-db is failed"},
		{"start", "incompatible-parameters", "orders-db is incompatible-parameters"},
		{"snapshot", "inaccessible-encryption-credentials-recoverable", "orders-db is inaccessible-encryption-credentials-recoverable"},
		{"reboot", "storage-full", "orders-db is storage-full"},
	}
	for _, c := range cases {
		got := DatabaseUnusable(c.do, manifest.PinnedDatabase{ID: "orders-db", Kind: manifest.DatabaseInstance, State: c.state})
		if got != c.want {
			t.Errorf("DatabaseUnusable(%q, %q) = %q, want %q", c.do, c.state, got, c.want)
		}
	}
}
