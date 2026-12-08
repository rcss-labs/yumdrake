package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Two cf-origin services on one distribution, one behaviour each, in one step.
func batchCFOriginJob(step spec.Step) (spec.Job, spec.Inventory) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{
			"site": {Name: "site", Environments: map[string]spec.ServiceEnv{"dev": {Vars: map[string]string{"dist": "E1", "beh": "/app/*"}}}},
			"docs": {Name: "docs", Environments: map[string]spec.ServiceEnv{"dev": {Vars: map[string]string{"dist": "E1", "beh": "/docs/*"}}}},
		},
	}
	step.Name = "switch"
	step.Use = "cf-origin"
	step.Group = "fe"
	step.Distribution = "arn:aws:cloudfront::" + testAccount + ":distribution/{dist}"
	step.Behaviour = "{beh}"
	step.Origin = "green"
	job := spec.Job{
		ID: "cut", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "fe", Services: []string{"site", "docs"}}},
		Steps:  []spec.Step{step},
	}
	return job, inv
}

func TestCfOriginSharedDistributionAcceptsBatchSizeOne(t *testing.T) {
	job, inv := batchCFOriginJob(spec.Step{MaxParallel: 2, Batch: &spec.Batch{Size: 1, Wait: time.Minute}})
	sel := Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}}
	_, problems := Build(job, inv, "dev", sel)
	if len(problems) != 0 {
		t.Fatalf("batch size 1 should switch one service at a time, problems: %v", problems)
	}
}

func TestCfOriginSharedDistributionRefusesParallelSwitching(t *testing.T) {
	cases := []struct {
		name string
		step spec.Step
		want string
	}{
		{
			name: "batch size two",
			step: spec.Step{Batch: &spec.Batch{Size: 2}},
			want: `services "docs" and "site" use the same distribution in step "switch": set max_parallel: 1 or batch size 1 so they switch one after the other`,
		},
		{
			name: "unlimited",
			step: spec.Step{},
			want: `set max_parallel: 1 or batch size 1 so they switch one after the other`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, inv := batchCFOriginJob(tc.step)
			sel := Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}}
			_, problems := Build(job, inv, "dev", sel)
			if !strings.Contains(problems.Error(), tc.want) {
				t.Errorf("problems = %v, want %q", problems, tc.want)
			}
		})
	}
}
