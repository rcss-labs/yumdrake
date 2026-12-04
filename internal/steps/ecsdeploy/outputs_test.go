package ecsdeploy_test

import "testing"

func TestADeployReportsTheRevisionItPutOnTheServiceAndTheImageDigestInIt(t *testing.T) {
	f := newFixture(t)
	out := f.run()
	f.want(out, "succeeded")
	if len(out.Outputs) != 2 || out.Outputs["task_definition"] != "web:8" || out.Outputs["image_digest"] != digest {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

// A revision an earlier attempt registered is the one this leg put on the service.
func TestAfterATakeoverTheRevisionIsTheAdoptedOne(t *testing.T) {
	f := newFixture(t)
	f.ecs.addTD(8, stamp(runID, legID))
	out := f.run()
	f.want(out, "succeeded")
	if out.Outputs["task_definition"] != "web:8" || out.Outputs["image_digest"] != digest {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestADeployThatFailedReportsNoOutputs(t *testing.T) {
	f := newFixture(t)
	f.ecs.registerErr = refusal(400, "AccessDeniedException")
	out := f.run()
	f.want(out, "failed")
	if len(out.Outputs) != 0 {
		t.Errorf("outputs = %v", out.Outputs)
	}
}
