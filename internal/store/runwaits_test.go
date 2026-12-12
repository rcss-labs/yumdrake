package store

import "testing"

func TestWaitKindOf(t *testing.T) {
	t.Parallel()
	tests := []struct{ state, reason, want string }{
		{"waiting_approval", "", WaitApproval},
		{"queued", "waiting for run #12", WaitLock},
		{"queued", "frozen: release freeze", WaitFreeze},
		{"running", "waiting for capacity in prod", WaitCapacity},
		{"running", "waiting for capacity in AWS account 123456789012", WaitCapacity},
		{"running", "", ""},
		{"running", "Running the steps for a finished run", ""},
		{"failed", "waiting for run #3", ""},
	}
	for _, tt := range tests {
		if got := WaitKindOf(tt.state, tt.reason); got != tt.want {
			t.Errorf("WaitKindOf(%q, %q) = %q, want %q", tt.state, tt.reason, got, tt.want)
		}
	}
}
