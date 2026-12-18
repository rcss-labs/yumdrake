package approvaltest

import (
	"context"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
)

// Steps rely on the fake behaving like the real Waiter on re-attach and withdraw.
func TestFakeReattachesAndWithdrawUnblocksWait(t *testing.T) {
	f := &Fake{Block: true}
	leg := approval.Leg{RunID: 1, LegID: 7}
	first, err := f.Open(context.Background(), leg, approval.Request{Key: "apply"})
	if err != nil {
		t.Fatal(err)
	}
	again, _ := f.Open(context.Background(), leg, approval.Request{Key: "apply"})
	if again.ID != first.ID || len(f.Opened()) != 1 {
		t.Fatalf("second Open = %+v, opened %d, want the first request again", again, len(f.Opened()))
	}
	done := make(chan approval.Decision, 1)
	go func() {
		d, _ := f.Wait(context.Background(), first)
		done <- d
	}()
	if err := f.Withdraw(context.Background(), first, "approved in TerraDuckTel by bob"); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-done:
		if d.Outcome != approval.Cancelled {
			t.Fatalf("outcome = %q, want cancelled", d.Outcome)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Wait did not return after Withdraw")
	}
}

func TestDecidedByNamesEachDecider(t *testing.T) {
	d := approval.Decision{By: []approval.Person{{Name: "Alice"}, {Email: "bob@example.org"}}}
	if got := d.DecidedBy(); got != "Alice, bob@example.org" {
		t.Fatalf("DecidedBy = %q", got)
	}
}
