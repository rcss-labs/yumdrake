package s3publish

import "testing"

// otherAccount owns a bucket the step names but whose account the step does not.
const otherAccount = "999988887777"

// A bucket of another account that the destination account's role can reach
// through a bucket policy is not this step's destination: the requests carry
// the destination account as the expected bucket owner, S3 answers 403, and
// nothing is written or deleted there.
func TestPublishToABucketOfAnotherAccountChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"index.html": "old", "gone.js": "old"})
	f.folder(map[string]string{"index.html": "new", "new.css": "css"})
	f.world.owners[siteBucket] = otherAccount

	f.want(f.run(), "failed")
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"index.html": "old", "gone.js": "old"}) {
		t.Errorf("the other account's bucket was changed: %v", got)
	}

	f.world.owners[siteBucket] = dstAccount
	f.want(f.run(), "succeeded")
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"index.html": "new", "new.css": "css"}) {
		t.Errorf("a bucket of the destination account was not published: %v", got)
	}
}

func TestRestoreToABucketOfAnotherAccountChangesNothing(t *testing.T) {
	f, r := aSite(t)
	before := liveFiles(f.world, "live/")
	f.world.owners[siteBucket] = otherAccount

	f.wantRestored(f.restore(r), "failed", r)
	if got := liveFiles(f.world, "live/"); !equalMaps(got, before) {
		t.Errorf("the other account's bucket was changed: %v, was %v", got, before)
	}
}
