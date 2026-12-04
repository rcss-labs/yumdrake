package githubworkflow

import "testing"

func TestAWorkflowReportsItsRunLinkAndConclusion(t *testing.T) {
	f := newFixture(t, completed("success"))
	out := f.run()
	f.want(out, "succeeded")
	if len(out.Outputs) != 2 || out.Outputs["run_url"] != runLink || out.Outputs["conclusion"] != "success" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestARunTheLegFollowedAfterARestartReportsItToo(t *testing.T) {
	f := newFixture(t, completed("success"))
	f.env.Resumed = []byte(`{"run_id":4001,"url":"` + runLink + `"}`)
	out := f.run()
	f.want(out, "succeeded")
	if out.Outputs["run_url"] != runLink || out.Outputs["conclusion"] != "success" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestAFailedWorkflowReportsNoOutputs(t *testing.T) {
	f := newFixture(t, completed("failure"))
	out := f.run()
	f.want(out, "failed")
	if len(out.Outputs) != 0 {
		t.Errorf("outputs = %v", out.Outputs)
	}
}
