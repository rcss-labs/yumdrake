package lambdadeploy

import "testing"

func TestADeployReportsTheVersionItPublishedAndTheCodeItPut(t *testing.T) {
	f := newFixture(t)
	out := f.run()
	f.want(out, "succeeded")
	version := f.published()[0].number
	if len(out.Outputs) != 2 || out.Outputs["version"] != version || out.Outputs["code_sha256"] != zipHash(t, folderFiles) {
		t.Errorf("outputs = %v, want version %s and the hash of the package", out.Outputs, version)
	}
}

func TestADeployOfCodeTheFunctionAlreadyHoldsReportsWhatIsThere(t *testing.T) {
	f := newFixture(t)
	f.aws.codeSHA = zipHash(t, folderFiles)
	out := f.run()
	f.want(out, "succeeded")
	if !f.result(out).Unchanged {
		t.Fatal("the update should have been skipped")
	}
	if out.Outputs["version"] != f.published()[0].number || out.Outputs["code_sha256"] != zipHash(t, folderFiles) {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestADeployWithoutAnAliasReportsItsVersionToo(t *testing.T) {
	f := newFixture(t)
	f.plan.Lambda.Alias, f.plan.Lambda.AliasVersion, f.plan.Lambda.Restorable = "", "", false
	out := f.run()
	f.want(out, "succeeded")
	if out.Outputs["version"] != f.published()[0].number {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestADeployThatFailedReportsNoOutputs(t *testing.T) {
	f := newFixture(t)
	f.plan.Lambda.PackageType = "Image" // the function holds a zip: nothing is changed
	out := f.run()
	if out.State != "failed" || len(out.Outputs) != 0 {
		t.Errorf("outcome = %+v", out)
	}
}
