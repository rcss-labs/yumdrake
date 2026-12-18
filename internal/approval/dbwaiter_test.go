package approval

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestDBWaiterRefusesBadRequestsBeforeTouchingTheDatabase(t *testing.T) {
	t.Parallel()
	w := &DBWaiter{} // no database: every case must be refused before one is needed
	named := spec.Approvers{Groups: []string{"release"}}
	cases := map[string]Request{
		"empty key":         {From: named},
		"nobody named":      {Key: "k"},
		"too many required": {Key: "k", From: named, Required: spec.MaxApprovalRequired + 1},
		"negative required": {Key: "k", From: named, Required: -1},
		"expires too long":  {Key: "k", From: named, Expires: spec.MaxApprovalExpires + time.Second},
		"negative expires":  {Key: "k", From: named, Expires: -time.Second},
	}
	for name, req := range cases {
		if _, err := w.Open(context.Background(), Leg{RunID: 1, LegID: 1}, req); err == nil || !strings.Contains(err.Error(), "approval request") {
			t.Errorf("%s: Open = %v, want a refusal", name, err)
		}
	}
}
