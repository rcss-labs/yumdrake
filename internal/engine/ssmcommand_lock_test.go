package engine

import (
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// An ssm-command step selects instances through the ec2 block, so it must
// take the same selector lock an ec2-action step on that block takes.
func TestSSMCommandTakesEC2SelectorLock(t *testing.T) {
	job, inv := taggedFixture()
	selection := Selection{"stack": {Services: map[string]string{"jump": ""}}}
	wantLock := "ec2:" + testAccount + ":eu-central-1:Role=jump"

	ec2Job := job
	ec2Job.Steps = []spec.Step{{Name: "stop-box", Use: "ec2-action", Do: "stop", Group: "stack"}}
	ec2Built, problems := Build(ec2Job, inv, "dev", selection)
	if len(problems) != 0 {
		t.Fatalf("ec2-action problems: %v", problems)
	}

	ssmJob := job
	ssmJob.Steps = []spec.Step{{Name: "run-command", Use: "ssm-command", Shell: "true", Group: "stack"}}
	ssmBuilt, problems := Build(ssmJob, inv, "dev", selection)
	if len(problems) != 0 {
		t.Fatalf("ssm-command problems: %v", problems)
	}

	if !slices.Contains(ec2Built.Resources, wantLock) {
		t.Fatalf("ec2-action resources %v lack %q", ec2Built.Resources, wantLock)
	}
	if !slices.Contains(ssmBuilt.Resources, wantLock) {
		t.Errorf("ssm-command resources %v lack the ec2 selector lock %q", ssmBuilt.Resources, wantLock)
	}
}
