package s3action

import (
	"context"
	"strings"
	"testing"
)

// otherAccount owns a bucket the step names but whose account the step does not.
const otherAccount = "999988887777"

func putFixture(t *testing.T, owner string) *fixture {
	t.Helper()
	f := newFixture(t, putPlan("s3://site-bucket/releases/site.zip"))
	if _, err := f.workspace().WriteFile(context.Background(), "out/site.zip", strings.NewReader("payload")); err != nil {
		t.Fatal(err)
	}
	f.world.owners["site-bucket"] = owner
	return f
}

func deleteFixture(t *testing.T, owner string) *fixture {
	t.Helper()
	f := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a"))
	f.world.put(dstAccount, "site-bucket/old/a", []byte("1"))
	f.world.owners["site-bucket"] = owner
	return f
}

// A bucket of another account that the step's account can reach through a
// bucket policy is not the step's bucket: the requests carry the step's account
// as the expected owner, S3 answers 403, and nothing is written there.
func TestPutToABucketOfAnotherAccountWritesNothing(t *testing.T) {
	f := putFixture(t, otherAccount)
	f.want(f.run(), "failed")
	if got := f.world.keys(dstAccount, "site-bucket/"); len(got) != 0 {
		t.Errorf("the other account's bucket was written: %v", got)
	}

	same := putFixture(t, dstAccount)
	same.want(same.run(), "succeeded")
	if got, ok := same.world.get(dstAccount, "site-bucket/releases/site.zip"); !ok || string(got) != "payload" {
		t.Errorf("a bucket of the step's account holds %q (found %v)", got, ok)
	}
}

func TestDeleteInABucketOfAnotherAccountDeletesNothing(t *testing.T) {
	f := deleteFixture(t, otherAccount)
	f.want(f.run(), "failed")
	if _, ok := f.world.get(dstAccount, "site-bucket/old/a"); !ok {
		t.Error("an object of the other account's bucket was deleted")
	}

	same := deleteFixture(t, dstAccount)
	same.want(same.run(), "succeeded")
	if _, ok := same.world.get(dstAccount, "site-bucket/old/a"); ok {
		t.Error("an object of a bucket of the step's account was not deleted")
	}
}
