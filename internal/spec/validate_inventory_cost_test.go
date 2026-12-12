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

// cappedPerServiceJob is a job at the caps (200 steps) whose steps write
// {service} and {env}, with an inventory of 200 services in 20 environments:
// every step is evaluated once per service and environment (issue #66).
func cappedPerServiceJob(tb testing.TB) (Job, Inventory) {
	tb.Helper()
	const services, environments, steps = 200, 20, 200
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
		fmt.Fprintf(&list, "  - {name: p%d, use: s3-publish, group: g, from: dist, to: \"s3://{bucket}/{env}/{service}/p%d/\", to_account: \"{account}\"}\n", i, i)
	}
	job, problems := ParseJob("jobs/capped.yaml", []byte(jobYAML("  g:\n    services: ["+strings.Join(serviceNames, ", ")+"]\n", list.String())))
	if len(problems) > 0 {
		tb.Fatalf("parse: %v", problems)
	}
	job.Labels = []string{"dev"}
	return job, inv
}

func BenchmarkValidateCappedPerServiceJob(b *testing.B) {
	job, inv := cappedPerServiceJob(b)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ValidateJob(job, inv)
	}
}
