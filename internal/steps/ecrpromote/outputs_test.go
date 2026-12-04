package ecrpromote_test

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
)

func TestPromoteReportsTheDigestItPutAndTheOneItFoundThere(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	out := f.run()
	f.want(out, "succeeded")
	if len(out.Outputs) != 1 || out.Outputs["image_digest"] != f.digest {
		t.Errorf("after a copy: outputs = %v, want %s", out.Outputs, f.digest)
	}
	// The image is there already: nothing is put, and the digest is still given.
	f.env = &runnertest.Env{}
	out = f.run()
	f.want(out, "succeeded")
	if res := f.result(out); res.Copied {
		t.Fatalf("result = %+v: nothing should have been copied", res)
	}
	if len(out.Outputs) != 1 || out.Outputs["image_digest"] != f.digest {
		t.Errorf("when it was there: outputs = %v, want %s", out.Outputs, f.digest)
	}
}
