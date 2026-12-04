package s3publish

import "testing"

func TestPublishReportsWhereItPublished(t *testing.T) {
	f := newFixture(t)
	f.folder(map[string]string{"index.html": "<html>"})
	out := f.run()
	f.want(out, "succeeded")
	want := "s3://" + siteBucket + "/live/"
	if len(out.Outputs) != 1 || out.Outputs["location"] != want {
		t.Errorf("outputs = %v, want location %s", out.Outputs, want)
	}
}

func TestAPublishThatFoundNothingToChangeStillReportsWhereItPublished(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"index.html": "same"})
	f.folder(map[string]string{"index.html": "same"})
	out := f.run()
	f.want(out, "succeeded")
	if res := f.result(out); res.Uploaded != 0 || res.Unchanged != 1 {
		t.Fatalf("result = %+v: expected nothing to upload", res)
	}
	if out.Outputs["location"] != "s3://"+siteBucket+"/live/" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}
