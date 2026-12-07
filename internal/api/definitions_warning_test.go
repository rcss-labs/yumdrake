package api

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// A warning is listed with the problems but is not counted as one, so a
// runnable job with only warnings is not shown as having problems.
func TestSummarizeCountsProblemsNotWarnings(t *testing.T) {
	job := store.JobSource{
		Runnable: true,
		Problems: []byte(`[{"file":"a.yaml","line":3,"message":"careful","warning":true},{"file":"a.yaml","line":9,"message":"broken"}]`),
	}
	summary, problems, err := summarize(job, nil)
	if err != nil {
		t.Fatal(err)
	}
	if summary.ProblemCount != 1 || len(problems) != 2 {
		t.Errorf("problem_count = %d, listed = %d; want 1 and 2", summary.ProblemCount, len(problems))
	}
}
