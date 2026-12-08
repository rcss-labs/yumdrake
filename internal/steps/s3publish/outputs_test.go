package s3publish

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/queue"
)

func TestAPublishThatFoundNothingToChangeStillReportsWhereItPublished(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture)
		check func(t *testing.T, f *fixture, out queue.Outcome)
	}{
		{
			name: "publish that uploads reports its location",
			setup: func(f *fixture) {
				f.folder(map[string]string{"index.html": "<html>"})
			},
			check: func(t *testing.T, f *fixture, out queue.Outcome) {
				want := "s3://" + siteBucket + "/live/"
				if len(out.Outputs) != 1 || out.Outputs["location"] != want {
					t.Errorf("outputs = %v, want location %s", out.Outputs, want)
				}
			},
		},
		{
			name: "publish that found nothing to change reports its location",
			setup: func(f *fixture) {
				f.live(map[string]string{"index.html": "same"})
				f.folder(map[string]string{"index.html": "same"})
			},
			check: func(t *testing.T, f *fixture, out queue.Outcome) {
				if res := f.result(out); res.Uploaded != 0 || res.Unchanged != 1 {
					t.Fatalf("result = %+v: expected nothing to upload", res)
				}
				if out.Outputs["location"] != "s3://"+siteBucket+"/live/" {
					t.Errorf("outputs = %v", out.Outputs)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			out := f.run()
			f.want(out, "succeeded")
			tc.check(t, f, out)
		})
	}
}
