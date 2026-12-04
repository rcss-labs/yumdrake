package runcode

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// RunSecretCheck returns the function that, given the manifest of a run, says
// which texts hold a value of any secret the run's steps use (a run-code step
// anywhere in the run, not only the step asking). The outputs of other actions
// are checked with it: a Lambda that returns a secret the run reads must not
// have it stored as an output. Each secret is read once, with the runner's own
// identity, only to be compared; the value is never stored or logged. The
// function it returns is nil for a run without secrets. An error names the
// secret and the AWS error code, never a value.
func RunSecretCheck(client SecretsAPI) func(ctx context.Context, manifestJSON []byte) (func(string) bool, error) {
	return func(ctx context.Context, manifestJSON []byte) (func(string) bool, error) {
		var m manifest.Manifest
		if err := json.Unmarshal(manifestJSON, &m); err != nil {
			return nil, fmt.Errorf("the run's plan cannot be read")
		}
		var planned []manifest.PlannedSecret
		seen := map[string]bool{}
		for _, service := range m.Services {
			for _, step := range service.Steps {
				for _, secret := range step.Secrets {
					if !seen[secret.ARN] {
						seen[secret.ARN] = true
						planned = append(planned, secret)
					}
				}
			}
		}
		if len(planned) == 0 {
			return nil, nil
		}
		values := make([]string, 0, len(planned))
		for _, secret := range planned {
			region := regionOf(secret.ARN)
			if client == nil || region == "" {
				return nil, fmt.Errorf("secret %q cannot be read here", secret.Name)
			}
			got, err := client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(secret.ARN)},
				func(o *secretsmanager.Options) { o.Region = region })
			if err != nil {
				return nil, fmt.Errorf("secret %q could not be read (%s)", secret.Name, codeOf(err))
			}
			if got.SecretString != nil {
				values = append(values, *got.SecretString)
			}
		}
		return newMasker(values).holds, nil
	}
}
