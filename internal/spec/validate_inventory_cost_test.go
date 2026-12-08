package spec

import (
	"fmt"
	"strings"
	"testing"
)

// Legs that fill in the same values share one evaluation, so a step that writes
// no per-service placeholder is evaluated once per environment, not once per
// service and environment. The count does not depend on the machine's speed.
func TestStepsWithoutPerServicePlaceholdersAreEvaluatedOncePerEnvironment(t *testing.T) {
	const services, environments, steps = 50, 4, 10
	inv := Inventory{Services: map[string]Service{}}
	for e := 0; e < environments; e++ {
		inv.Environments = append(inv.Environments, Environment{Name: fmt.Sprintf("dev%d", e), Label: "dev", AWSAccount: fmt.Sprintf("%012d", 100000000000+e)})
	}
	var serviceNames []string
	for s := 0; s < services; s++ {
		name := fmt.Sprintf("svc%d", s)
		serviceNames = append(serviceNames, name)
		service := Service{Name: name, Environments: map[string]ServiceEnv{}}
		for _, environment := range inv.Environments {
			service.Environments[environment.Name] = ServiceEnv{Vars: map[string]string{"bucket": "shared"}}
		}
		inv.Services[name] = service
	}
	var list strings.Builder
	for i := 0; i < steps; i++ {
		fmt.Fprintf(&list, "  - {name: p%d, use: s3-publish, group: g, from: dist, to: \"s3://{bucket}/site/{label}/\", to_account: \"{account}\"}\n", i)
	}
	job, problems := ParseJob("jobs/shared.yaml", []byte(jobYAML("  g:\n    services: ["+strings.Join(serviceNames, ", ")+"]\n", list.String())))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	job.Labels = []string{"dev"}

	var evaluated int
	onStepEvaluation = func() { evaluated++ }
	t.Cleanup(func() { onStepEvaluation = nil })
	_ = ValidateJob(job, inv) // workspace-read problems of this synthetic job do not matter here
	if want := steps * environments; evaluated != want {
		t.Errorf("evaluations = %d, want %d (steps x environments), not one per service", evaluated, want)
	}
}
