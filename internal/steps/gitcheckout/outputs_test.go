package gitcheckout

import "testing"

func TestCheckoutReportsTheCommitItCheckedOut(t *testing.T) {
	f := newFixture(t, normalArchive(t))
	out := f.run()
	f.want(out, "succeeded")
	if len(out.Outputs) != 1 || out.Outputs["commit"] != commit {
		t.Errorf("outputs = %v, want commit %s", out.Outputs, commit)
	}
}
