package terraducktel

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/rcss-labs/yumdrake/internal/queue"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
)

const (
	// minSecretLength is the shortest value that can be masked.
	minSecretLength   = 4
	mask              = "***"
	secretReadTimeout = 30 * time.Second
)

// SecretsAPI is the part of the Secrets Manager client the leg uses to read
// the values of the step's secret variables; *secretsmanager.Client and
// runcode.SecretsAPI satisfy it.
type SecretsAPI interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// readSecrets reads each secret variable once and builds the mask. A leg
// that has no secret variables needs no client. Messages name the secret and
// the AWS error code, never a value.
func (l *leg) readSecrets() ([]tdt.Variable, *queue.Outcome) {
	var vars []tdt.Variable
	if len(l.plan.SecretVariables) == 0 {
		return nil, nil
	}
	for _, secret := range l.plan.SecretVariables {
		value, out := l.readSecret(secret.Name, secret.ARN)
		if out != nil {
			return nil, out
		}
		vars = append(vars, tdt.Variable{Key: secret.Env, Value: value, IsSecret: true})
	}
	l.mask = buildMask(vars)
	for _, secret := range l.plan.SecretVariables {
		l.log("info", fmt.Sprintf("%s ← secret %s (sent as a secret variable, masked in this log)", secret.Env, secret.Name))
	}
	return vars, nil
}

func (l *leg) readSecret(name, arn string) (string, *queue.Outcome) {
	region := regionOf(arn)
	if l.x.d.Secrets == nil || region == "" {
		l.env.Log("error", fmt.Sprintf("The secret %q cannot be read here; %s.", name, l.notStarted()))
		out := l.end("failed", fmt.Sprintf("the secret %q cannot be read here: %s", name, l.notStarted()), "the runner has no Secrets Manager client or the pinned ARN is not a Secrets Manager ARN")
		return "", &out
	}
	ctx, cancel := context.WithTimeout(l.ctx, secretReadTimeout)
	defer cancel()
	got, err := l.x.d.Secrets.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(arn)},
		func(o *secretsmanager.Options) { o.Region = region })
	if err != nil {
		code := awsCode(err)
		l.env.Log("error", fmt.Sprintf("The secret %q could not be read (%s); %s.", name, code, l.notStarted()))
		state := "failed"
		if l.ctx.Err() != nil {
			state = "unknown"
		}
		out := l.end(state, fmt.Sprintf("could not read the secret %q: %s", name, code), "the runner's role needs secretsmanager:GetSecretValue on it")
		return "", &out
	}
	if got.SecretString == nil {
		l.env.Log("error", fmt.Sprintf("The secret %q is a binary secret; only text secrets can be used.", name))
		out := l.end("failed", fmt.Sprintf("the secret %q is not a text secret", name), "")
		return "", &out
	}
	value := *got.SecretString
	if len(value) < minSecretLength {
		l.env.Log("error", fmt.Sprintf("The secret %q is shorter than %d characters, which cannot be masked; %s.", name, minSecretLength, l.notStarted()))
		out := l.end("failed", fmt.Sprintf("secret %q is shorter than %d characters", name, minSecretLength), "a value that short cannot be masked without destroying the log, so a step may not use it")
		return "", &out
	}
	return value, nil
}

// awsCode is the error code of an AWS API error, or RequestFailed.
func awsCode(err error) string {
	var coded interface{ ErrorCode() string }
	if asErr(err, &coded) && coded.ErrorCode() != "" {
		return coded.ErrorCode()
	}
	return "RequestFailed"
}

func regionOf(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) < 7 || parts[2] != "secretsmanager" {
		return ""
	}
	return parts[3]
}

// buildMask returns the function that replaces every secret value (and each
// line of a multi-line one) with ***, longest first.
func buildMask(vars []tdt.Variable) func(string) string {
	needles := map[string]bool{}
	for _, v := range vars {
		needles[v.Value] = true
		for _, line := range strings.Split(v.Value, "\n") {
			if line = strings.TrimSpace(line); len(line) >= minSecretLength {
				needles[line] = true
			}
		}
	}
	ordered := make([]string, 0, len(needles))
	for needle := range needles {
		ordered = append(ordered, needle)
	}
	sort.Slice(ordered, func(i, j int) bool {
		return len(ordered[i]) > len(ordered[j]) || len(ordered[i]) == len(ordered[j]) && ordered[i] < ordered[j]
	})
	return func(text string) string {
		for _, needle := range ordered {
			text = strings.ReplaceAll(text, needle, mask)
		}
		return text
	}
}

// notStarted says what a failed secret read left behind: before the create
// nothing was started; after it, the existing run is not followed.
func (l *leg) notStarted() string {
	if l.runExists {
		return "the existing TerraDuckTel run is not followed"
	}
	return "nothing was started"
}
