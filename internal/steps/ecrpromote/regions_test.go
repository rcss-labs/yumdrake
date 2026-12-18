package ecrpromote_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

func regionURI(region string) string {
	return runAccount + ".dkr.ecr." + region + ".amazonaws.com/" + destRepo
}

// withRegions adds the regions to the plan, each with an empty repository.
func (f *fixture) withRegions(regions ...string) {
	f.t.Helper()
	f.pinSize()
	for _, region := range regions {
		f.world.AddRepository(runAccount, region, destRepo, false)
		f.plan.Regions = append(f.plan.Regions, manifest.PromoteRegion{Region: region, To: regionURI(region)})
	}
}

func TestPromoteCopiesIntoEveryRegion(t *testing.T) {
	f := newFixture(t)
	f.withRegions("eu-central-1", "us-east-1")
	out := f.run()
	f.want(out, "succeeded")
	for _, region := range []string{destRegion, "eu-central-1", "us-east-1"} {
		if got := f.world.Tag(runAccount, region, destRepo, version); got != f.digest {
			t.Errorf("tag in %s = %q", region, got)
		}
	}
	if want := destURI + "@" + f.digest; out.Outputs["image_uri"] != want {
		t.Errorf("image_uri = %q, want %q", out.Outputs["image_uri"], want)
	}
	want := fmt.Sprintf(`{"eu-central-1":%q,"eu-west-1":%q,"us-east-1":%q}`,
		regionURI("eu-central-1")+"@"+f.digest, destURI+"@"+f.digest, regionURI("us-east-1")+"@"+f.digest)
	if out.Outputs["image_uris"] != want {
		t.Errorf("image_uris = %s\nwant %s", out.Outputs["image_uris"], want)
	}
	if out.Outputs["image_digest"] != f.digest || len(out.Outputs) != 3 {
		t.Errorf("outputs = %v", out.Outputs)
	}
	res := f.result(out)
	if len(res.Regions) != 2 || res.Regions[0].Region != "eu-central-1" || !res.Regions[0].Copied || res.Regions[1].Layers != 4 {
		t.Errorf("regions = %+v", res.Regions)
	}
}

func TestPromoteAlreadyThereInOneRegionCopiesTheOther(t *testing.T) {
	f := newFixture(t)
	f.withRegions("eu-central-1", "us-east-1")
	there, _ := f.world.PushImage(runAccount, "eu-central-1", destRepo, configBlob, [][]byte{layerOne, layerTwo, layerThree}, version)
	if there != f.digest {
		t.Fatalf("the same image has digest %s, want %s", there, f.digest)
	}
	out := f.run()
	f.want(out, "succeeded")
	res := f.result(out)
	if !res.Copied || res.Regions[0].Copied || !res.Regions[1].Copied {
		t.Errorf("result = %+v", res)
	}
	if f.world.Tag(runAccount, "us-east-1", destRepo, version) != f.digest {
		t.Error("us-east-1 was not copied")
	}
}

func TestPromoteRegionFailureStopsAndNamesTheRegion(t *testing.T) {
	f := newFixture(t)
	f.withRegions("eu-central-1", "us-east-1", "us-west-2")
	f.world.RemoveRepository(runAccount, "us-east-1", destRepo)
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "us-east-1") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if f.world.Tag(runAccount, destRegion, destRepo, version) != f.digest || f.world.Tag(runAccount, "eu-central-1", destRepo, version) != f.digest {
		t.Error("the regions done before the failure must keep their image")
	}
	if f.world.HasImage(runAccount, "us-west-2", destRepo, f.digest) {
		t.Error("the leg went on after a region failed")
	}
}

func TestPromoteExtraRegionsUseTheirOwnLedgerKeys(t *testing.T) {
	f := newFixture(t)
	f.withRegions("us-east-1")
	f.want(f.run(), "succeeded")
	keys := strings.Join(f.env.DoKeys(), "\n")
	for _, want := range []string{"put-image:" + version + ":" + f.digest, "put-image:us-east-1:" + version + ":" + f.digest} {
		if !strings.Contains("\n"+keys+"\n", "\n"+want+"\n") {
			t.Errorf("ledger keys %v lack %q", f.env.DoKeys(), want)
		}
	}
}

func TestPromoteRefusesARegionURIInAnotherAccount(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.plan.Regions = []manifest.PromoteRegion{{Region: "us-east-1", To: "999999999999.dkr.ecr.us-east-1.amazonaws.com/" + destRepo}}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "999999999999") && !strings.Contains(out.FailureShort, runAccount) {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}
