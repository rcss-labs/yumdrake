package engine

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// batchFixture is a group of five services (s1..s5) with one deploy step
// carrying the given batch.
func batchFixture(batch *spec.Batch, when string) (spec.Job, spec.Inventory, Selection) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "prod", Label: "prod", AWSAccount: testAccount}},
		Services:     map[string]spec.Service{},
	}
	names := []string{"s1", "s2", "s3", "s4", "s5"}
	services := map[string]string{}
	for _, name := range names {
		inv.Services[name] = spec.Service{Name: name, Environments: map[string]spec.ServiceEnv{
			"prod": {ECSService: ecsARN(name + "-prod")},
		}}
		services[name] = ""
	}
	job := spec.Job{
		ID: "rollout", Labels: []string{"prod"},
		Groups: []spec.Group{{ID: "g", Services: names}},
		Steps:  []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g", Batch: batch, When: when}},
	}
	return job, inv, Selection{"g": {Version: "1.0.0", Services: services}}
}

// batchesOf lists "service:wave" for the legs of the step, in creation order.
func batchesOf(built Built, step string) []string {
	var out []string
	for _, leg := range built.Legs[1:] {
		if built.Steps[*leg.StepID].Name == step {
			out = append(out, leg.Service+":"+strconv.Itoa(leg.Batch))
		}
	}
	return out
}

func TestBuildNumbersBatchWavesInGroupOrder(t *testing.T) {
	job, inv, sel := batchFixture(&spec.Batch{Size: 2, Wait: time.Minute}, "")
	built, problems := Build(job, inv, "prod", sel)
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if want := []string{"s1:1", "s2:1", "s3:2", "s4:2", "s5:3"}; !slices.Equal(batchesOf(built, "deploy"), want) {
		t.Errorf("legs = %v, want %v", batchesOf(built, "deploy"), want)
	}
	if built.Steps[0].BatchSize != 2 || built.Steps[0].BatchWait != time.Minute {
		t.Errorf("step batch = %d / %v, want 2 / 1m", built.Steps[0].BatchSize, built.Steps[0].BatchWait)
	}
}

func TestBuildNumbersBatchWavesWithWhenDroppingALeg(t *testing.T) {
	job, inv, sel := batchFixture(&spec.Batch{Size: 2}, `{service} != "s2"`)
	built, problems := Build(job, inv, "prod", sel)
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	// The dropped leg leaves no hole: the four that run fill waves of two.
	if want := []string{"s1:1", "s3:1", "s4:2", "s5:2"}; !slices.Equal(batchesOf(built, "deploy"), want) {
		t.Errorf("legs = %v, want %v", batchesOf(built, "deploy"), want)
	}
}

func TestBuildNumbersBatchWavesWithAPartialSelection(t *testing.T) {
	job, inv, sel := batchFixture(&spec.Batch{Size: 2}, "")
	delete(sel["g"].Services, "s1")
	delete(sel["g"].Services, "s3")
	built, problems := Build(job, inv, "prod", sel)
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if want := []string{"s2:1", "s4:1", "s5:2"}; !slices.Equal(batchesOf(built, "deploy"), want) {
		t.Errorf("legs = %v, want %v", batchesOf(built, "deploy"), want)
	}
}

func TestBuildNumbersBatchWavesWhenOneLegIsOneWave(t *testing.T) {
	job, inv, sel := batchFixture(&spec.Batch{Size: 3}, "")
	sel["g"] = GroupSelection{Version: "1.0.0", Services: map[string]string{"s4": ""}}
	built, problems := Build(job, inv, "prod", sel)
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if want := []string{"s4:1"}; !slices.Equal(batchesOf(built, "deploy"), want) {
		t.Errorf("legs = %v, want %v", batchesOf(built, "deploy"), want)
	}
}

func TestBuildNumbersNoWaveWithoutBatch(t *testing.T) {
	job, inv, sel := batchFixture(nil, "")
	built, problems := Build(job, inv, "prod", sel)
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, leg := range built.Legs {
		if leg.Batch != 0 {
			t.Errorf("leg %+v has batch %d, want 0", leg, leg.Batch)
		}
	}
	if built.Steps[0].BatchSize != 0 || built.Steps[0].BatchWait != 0 {
		t.Errorf("step = %+v, want no batch", built.Steps[0])
	}
}
