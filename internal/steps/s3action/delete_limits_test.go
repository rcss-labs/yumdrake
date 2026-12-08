package s3action

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func nothingDeleted(t *testing.T, f *fixture, want int) {
	t.Helper()
	for _, call := range f.world.callsBy(dstAccount) {
		if strings.Contains(call, "DeleteObjects") {
			t.Errorf("deleted although the objects changed: %s", call)
		}
	}
	if got := f.world.keys(dstAccount, "site-bucket/old/"); len(got) != want {
		t.Errorf("objects left = %v, want %d", got, want)
	}
}

func TestDeleteRefusesAnObjectThePlanDidNotSeeEvenWhenTheCountMatches(t *testing.T) {
	cases := []struct {
		name      string
		planned   []string
		objects   map[string]string
		wantShort string
	}{
		{
			name:      "same count, one object the plan did not see",
			planned:   []string{"old/a", "old/b"},
			objects:   map[string]string{"old/a": "1", "old/c": "1"}, // b went, c came: two objects, as planned
			wantShort: "the objects under s3://site-bucket/old/ changed since planning: 2 found, 2 planned",
		},
		{
			name:      "more objects than the plan showed",
			planned:   []string{"old/a"},
			objects:   map[string]string{"old/a": "a", "old/b": "b"},
			wantShort: "the objects under s3://site-bucket/old/ changed since planning: 2 found, 1 planned",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, deletePlan("s3://site-bucket/old/", 10, tc.planned...))
			for key, body := range tc.objects {
				f.world.put(dstAccount, "site-bucket/"+key, []byte(body))
			}
			out := f.run()
			f.want(out, "failed")
			if out.FailureShort != tc.wantShort {
				t.Errorf("failure = %q, want %q", out.FailureShort, tc.wantShort)
			}
			nothingDeleted(t, f, 2)
		})
	}
}

func TestDeleteOfALongListNeedsTheSameHashAsPlanned(t *testing.T) {
	var keys []string
	for i := 0; i < manifest.MaxPinnedObjects+50; i++ {
		keys = append(keys, fmt.Sprintf("old/%04d", i))
	}
	plan := deletePlan("s3://site-bucket/old/", 1000, keys...)
	if plan.Matched.Keys != nil || plan.Matched.KeysHash == "" {
		t.Fatalf("a long list must be pinned by its hash only: %+v", plan.Matched)
	}
	f := newFixture(t, plan)
	for _, key := range keys {
		f.world.put(dstAccount, "site-bucket/"+key, []byte("x"))
	}
	f.world.put(dstAccount, "site-bucket/old/zzz-new", []byte("x"))
	f.world.mu.Lock()
	delete(f.world.objects[dstAccount], "site-bucket/old/0000") // same count as planned, one key different
	f.world.mu.Unlock()
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed since planning: 250 found, 250 planned") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	nothingDeleted(t, f, 250)

	same := newFixture(t, plan)
	for _, key := range keys {
		same.world.put(dstAccount, "site-bucket/"+key, []byte("x"))
	}
	same.want(same.run(), "succeeded")
	nothingLeft := same.world.keys(dstAccount, "site-bucket/old/")
	if len(nothingLeft) != 0 {
		t.Errorf("left %d objects", len(nothingLeft))
	}
}

func TestDeleteChecksTheListingItDeletesNotOnlyTheOneBeforeIt(t *testing.T) {
	f := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a", "old/b"))
	f.world.put(dstAccount, "site-bucket/old/a", []byte("1"))
	f.world.put(dstAccount, "site-bucket/old/b", []byte("1"))
	lists := 0
	f.world.onCall = func(call string) {
		if strings.Contains(call, " ListObjectsV2 ") {
			lists++
			if lists == 2 { // the listing made for the change itself: an object came after the check before it
				f.world.put(dstAccount, "site-bucket/old/late", []byte("1"))
			}
		}
	}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed since planning") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	nothingDeleted(t, f, 3)
	if ops := f.env.OpsSnapshot(); len(ops) == 1 && ops[0].State == "done" {
		t.Errorf("the change was recorded as done: %+v", ops)
	}
}

func TestDeleteTakeoverOnlyDeletesWhatTheFirstAttemptCheckedAndSaved(t *testing.T) {
	f := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a", "old/b", "old/c"))
	f.world.put(dstAccount, "site-bucket/old/c", []byte("1"))
	f.world.put(dstAccount, "site-bucket/old/d", []byte("1")) // new since the first attempt
	f.env.Attempt = 2
	f.env.Resumed = []byte(`{"delete_keys":["old/a","old/b","old/c"]}`)
	f.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: "delete-objects", Key: "delete-objects:900", State: "intended"}}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "changed since planning") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	nothingDeleted(t, f, 2)

	g := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a", "old/b", "old/c"))
	g.world.put(dstAccount, "site-bucket/old/c", []byte("1"))
	g.env.Attempt = 2
	g.env.Resumed = []byte(`{"delete_keys":["old/a","old/b","old/c"]}`)
	g.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: "delete-objects", Key: "delete-objects:900", State: "intended"}}
	g.want(g.run(), "succeeded")
}

func TestDeleteSavesWhatItChecksBeforeDeleting(t *testing.T) {
	f := newFixture(t, deletePlan("s3://site-bucket/old/", 10, "old/a", "old/b"))
	f.world.put(dstAccount, "site-bucket/old/a", []byte("1"))
	f.world.put(dstAccount, "site-bucket/old/b", []byte("1"))
	f.want(f.run(), "succeeded")
	var saved struct {
		Keys []string `json:"delete_keys"`
	}
	if found, err := f.env.Resume(&saved); !found || err != nil || strings.Join(saved.Keys, ",") != "old/a,old/b" {
		t.Errorf("checkpoint = %v (found %v, %v)", saved.Keys, found, err)
	}
}
