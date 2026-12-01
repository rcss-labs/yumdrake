package spec

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// A job at every cap (200 steps, one group of 200 services) against an
// inventory of 20 environments must validate in about a second at most, since
// validation runs inside the global sync lock.
func TestValidatingACappedJobAgainstALargeInventoryStaysFast(t *testing.T) {
	const services, environments = 200, 20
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
			service.Environments[environment.Name] = ServiceEnv{
				ECSService:    "arn:aws:ecs:eu-west-1:111111111111:service/c/" + name,
				ECRRepository: "111111111111.dkr.ecr.eu-west-1.amazonaws.com/" + name,
				Vars:          map[string]string{"bucket": "b-" + name},
			}
		}
		inv.Services[name] = service
	}

	var steps strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&steps, "  - {name: p%d, use: s3-publish, group: g, from: dist, to: \"s3://{bucket}/site/{env}/{service}/\", to_account: \"100000000001\"}\n", i)
	}
	data := jobYAML("  g:\n    services: ["+strings.Join(serviceNames, ", ")+"]\n", steps.String())
	job, problems := ParseJob("jobs/big.yaml", []byte(data))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	job.Labels = []string{"dev"}

	start := time.Now()
	_ = ValidateJob(job, inv)
	took := time.Since(start)
	t.Logf("200 steps x %d services x %d environments validated in %s", services, environments, took)
	if took > 5*time.Second { // about 1s locally; the bound is generous for CI
		t.Errorf("validation took %s, want under 5s", took)
	}
}
