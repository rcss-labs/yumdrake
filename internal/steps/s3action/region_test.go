package s3action

import "testing"

func TestALegWhoseBucketRegionCannotBeFoundFailsWithoutCallingS3(t *testing.T) {
	plan := getPlan()
	plan.Source = pinOne("1.2.3/site.zip", []byte("x"))
	f := newFixture(t, plan)
	f.noRegion = true
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "could not find the region of bucket builds" {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if len(f.asked) != 0 || len(f.world.callsBy(srcAccount)) != 0 {
		t.Errorf("credentials asked %v, calls %v", f.asked, f.world.callsBy(srcAccount))
	}
}
