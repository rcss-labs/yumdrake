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

func TestAFailedCheckoutReportsNoOutputs(t *testing.T) {
	f := newFixture(t, nil)
	f.plan.Commit = ""
	out := f.run()
	if out.State != "failed" || len(out.Outputs) != 0 {
		t.Errorf("outcome = %+v", out)
	}
}
