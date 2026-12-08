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

func TestCfOriginSharedDistributionRefusesBatchSizeTwo(t *testing.T) {
	job, inv := batchCFOriginJob(spec.Step{Batch: &spec.Batch{Size: 2}})
	sel := Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}}
	_, problems := Build(job, inv, "dev", sel)
	want := `services "docs" and "site" use the same distribution in step "switch": set max_parallel: 1 or batch size 1 so they switch one after the other`
	if !strings.Contains(problems.Error(), want) {
		t.Errorf("problems = %v, want %q", problems, want)
	}
}

func TestCfOriginSharedDistributionStillRefusesUnlimited(t *testing.T) {
	job, inv := batchCFOriginJob(spec.Step{})
	sel := Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}}
	_, problems := Build(job, inv, "dev", sel)
	want := `set max_parallel: 1 or batch size 1 so they switch one after the other`
	if !strings.Contains(problems.Error(), want) {
		t.Errorf("problems = %v, want %q", problems, want)
	}
}
