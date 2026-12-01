package s3action

import (
	"bytes"
	"context"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

func TestGetOfAPrefixWhoseSecondObjectIsCutShortDoesNotSucceedOrStoreAFolder(t *testing.T) {
	plan := getPlan()
	plan.From, plan.To = "s3://builds/1.2.3/", "in"
	f := newFixture(t, plan)
	f.world.put(srcAccount, "builds/1.2.3/a", []byte("first object"))
	f.world.put(srcAccount, "builds/1.2.3/b", []byte("second object"))
	listed, _ := resolve.ListPrefix(context.Background(), acct{f.world, srcAccount, ""}, "builds", "1.2.3/")
	f.plan.Source = resolve.PinPrefix(listed)
	f.world.cut["builds/1.2.3/b"] = 3
	out := f.run()
	if out.State == "succeeded" {
		t.Fatalf("a truncated object was kept as a complete one\n%s", f.log())
	}
	if _, err := f.workspace().Stat(context.Background(), "in"); err == nil {
		t.Error("a folder entry exists although an object was cut short")
	}
	if stored := f.world.keys(runIdentity, workspaceBkt+"/"); len(stored) != 0 {
		t.Errorf("workspace objects = %v", stored)
	}
}

func TestPutOfAWorkspaceFileCutShortWritesNothingCompleteAndDoesNotSucceed(t *testing.T) {
	f := newFixture(t, putPlan("s3://site-bucket/releases/site.zip"))
	if _, err := f.workspace().WriteFile(context.Background(), "out/site.zip", bytes.NewReader(bytes.Repeat([]byte("0123456789"), 300))); err != nil {
		t.Fatal(err)
	}
	f.world.cut["/files/out/site.zip"] = 1500 // past the first 1024-byte part
	out := f.run()
	if out.State == "succeeded" {
		t.Fatalf("a truncated read was uploaded as complete\n%s", f.log())
	}
	if got := f.world.keys(dstAccount, "site-bucket/"); len(got) != 0 {
		t.Errorf("the destination holds %v", got)
	}
}
