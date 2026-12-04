package spec

import "testing"

// A promote can be repeated whole: the destination is read first, the layers it
// holds are skipped, an image already there is accepted, a version tag on
// another image is refused and never moved, and the extra tag is put again to
// the same digest. A new try has no recorded operations and needs none.
func TestECRPromoteMayBeRetried(t *testing.T) {
	job, problems := ParseJob("jobs/promote.yaml", []byte(jobYAML(promoteGroup,
		"  - {name: promote, use: ecr-promote, group: backends, from: apps/api, retry: {attempts: 3, wait: 5s}}\n")))
	if len(problems) > 0 {
		t.Fatalf("a promote is safe to repeat: %v", problems)
	}
	if step, _ := job.Step("promote"); step.Retry == nil || step.Retry.Attempts != 3 {
		t.Errorf("promote = %+v", step)
	}
}
