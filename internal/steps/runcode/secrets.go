package runcode

import (
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// A step's secrets reach the task in two ways that never meet Yumdrake's data:
//
//   - ECS reads each secret with the task definition's execution role when the
//     task starts and sets it as an environment variable of the container.
//   - The runner reads each value once (GetSecretValue, with the identity of the
//     secret's account: its own, or the deployment role of the environment's
//     account) only to mask it. The value lives in this process's memory for the length
//     of the leg; it is never stored, logged or put in an error.
//
// The value is masked twice. Inside the task, the start-up script pipes the
// code's stdout and stderr through an awk filter that replaces the value with
// ***, so CloudWatch Logs never receives it. The runner masks again when it
// copies the log into the run log (a second layer, which also covers whatever
// was written before the filter started). Both mask the value, its base64
// forms at the three byte alignments, and each line of a multi-line value.

// minSecretLength is the shortest value that is masked. A shorter one would
// destroy the log (every "a" would become ***) and says almost nothing to a
// reader, so a step whose secret is that short is refused instead.
const minSecretLength = 4

// mask is what replaces a secret in a log line.
const mask = "***"

// masker replaces secret values in log lines.
type masker struct{ needles []string }

// newMasker builds the masker of the values. A value shorter than
// minSecretLength adds nothing (the caller refuses such values before this).
func newMasker(values []string) *masker {
	seen := map[string]bool{}
	var needles []string
	add := func(n string) {
		if len(n) >= minSecretLength && !seen[n] {
			seen[n] = true
			needles = append(needles, n)
		}
	}
	for _, value := range values {
		lines := strings.Split(value, "\n")
		for _, line := range lines {
			line = strings.TrimSuffix(line, "\r")
			if len(line) >= minSecretLength {
				add(line)
				for k := 0; k < 3; k++ {
					add(base64Fragment(line, k))
				}
			}
		}
		if len(lines) > 1 { // the whole value, as it is when it is encoded in one piece
			for k := 0; k < 3; k++ {
				add(base64Fragment(value, k))
			}
		}
	}
	// Longest first, so a value that contains another is not left half masked.
	sort.SliceStable(needles, func(i, j int) bool { return len(needles[i]) > len(needles[j]) })
	return &masker{needles: needles}
}

// apply masks every occurrence of every needle in s.
func (m *masker) apply(s string) string {
	if m == nil {
		return s
	}
	for _, needle := range m.needles {
		s = strings.ReplaceAll(s, needle, mask)
	}
	return s
}

// base64Fragment is the part of the unpadded base64 of value that does not
// depend on what comes before or after it in a longer string that is encoded:
// k is how many bytes (0, 1 or 2) precede the value, which decides where the
// 3-byte groups fall. The characters that mix in a preceding byte, a following
// byte or padding are left out.
func base64Fragment(value string, k int) string {
	encoded := base64.RawStdEncoding.EncodeToString(append(make([]byte, k), value...))
	skip := (8*k + 5) / 6
	full := 8 * (k + len(value)) / 6
	if full <= skip || full > len(encoded) {
		return ""
	}
	return encoded[skip:full]
}

// regionOf returns the region of a Secrets Manager ARN.
func regionOf(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) < 7 || parts[2] != "secretsmanager" {
		return ""
	}
	return parts[3]
}

// SecretAccountMatchesTask returns an error when the pinned ARN of a step's
// secret is in another account than the one the step's task runs in. The plan
// checks this too; the runner repeats it because the manifest is what a leg
// trusts. ownAccount is Yumdrake's, where a step without run_in runs.
func SecretAccountMatchesTask(arn, secretName, stepName, taskAccount, ownAccount string) error {
	secretAccount, wellFormed := store.SecretARNAccount(arn)
	if !wellFormed {
		return fmt.Errorf("the pinned ARN of secret %q is not a Secrets Manager ARN", secretName)
	}
	if problem := store.SecretTaskAccountProblem(secretName, secretAccount, stepName, taskAccount, ownAccount); problem != "" {
		return errors.New(problem)
	}
	return nil
}

// checkSecretAccounts fails the leg before anything starts when a pinned secret
// is not in the account the task runs in (Yumdrake's own, or the run's
// environment account for a step with run_in), or when the runner does not
// know its own account.
func (l *leg) checkSecretAccounts() *queue.Outcome {
	if len(l.plan.Secrets) == 0 {
		return nil
	}
	own := l.x.d.SecretsAccount
	taskAccount := own
	if l.step.RunIn != "" { // the task runs in the environment's account
		taskAccount = l.task.Run.AWSAccount
	}
	if own == "" {
		const message = "the step uses secrets, but YUMDRAKE_SECRETS_ACCOUNT is not set on the runner"
		l.env.Log("error", message+"; the code was not started.")
		out := end("failed", message, "without it the runner cannot check that the step's secrets are in the account its task runs in")
		return &out
	}
	for _, secret := range l.plan.Secrets {
		if err := SecretAccountMatchesTask(secret.ARN, secret.Name, l.step.Name, taskAccount, own); err != nil {
			l.env.Log("error", err.Error()+"; the code was not started.")
			out := end("failed", err.Error(), "the plan pinned a secret that is not in the account the task runs in")
			return &out
		}
	}
	return nil
}

// loadMasks reads the value of each of the step's secrets, to mask it in the
// log. A value that cannot be read, or that is too short to be masked, fails
// the leg before any task starts: the code never runs unmasked. Errors name
// the secret and the AWS error code, never the value.
func (l *leg) loadMasks() *queue.Outcome {
	if len(l.plan.Secrets) == 0 {
		return nil
	}
	values := make([]string, 0, len(l.plan.Secrets))
	for _, secret := range l.plan.Secrets {
		value, out := l.fetchSecret(secret)
		if out != nil {
			return out
		}
		values = append(values, value)
	}
	l.masks = newMasker(values)
	for _, secret := range l.plan.Secrets {
		l.env.Log("info", fmt.Sprintf("%s ← secret %s (masked in this log)", secret.Env, secret.Name))
	}
	return nil
}

func (l *leg) fetchSecret(secret manifest.PlannedSecret) (string, *queue.Outcome) {
	region := regionOf(secret.ARN)
	if region == "" {
		l.env.Log("error", fmt.Sprintf("The secret %q cannot be read here, so its value cannot be masked.", secret.Name))
		out := end("failed", fmt.Sprintf("the secret %q cannot be read to mask it in the log", secret.Name), "the runner has no Secrets Manager client or the pinned ARN is not a Secrets Manager ARN")
		return "", &out
	}
	callCtx, cancel := l.callContext()
	defer cancel()
	got, err := l.x.secrets.GetSecretValue(withSession(callCtx, l.task.Run.ID), &secretsmanager.GetSecretValueInput{SecretId: aws.String(secret.ARN)},
		func(o *secretsmanager.Options) { o.Region = region })
	if errors.Is(err, errNoSecretsClient) {
		l.env.Log("error", fmt.Sprintf("The secret %q cannot be read here, so its value cannot be masked.", secret.Name))
		out := end("failed", fmt.Sprintf("the secret %q cannot be read to mask it in the log", secret.Name), "the runner has no Secrets Manager client for the secret's account or the pinned ARN is not a Secrets Manager ARN")
		return "", &out
	}
	if err != nil {
		l.env.Log("error", fmt.Sprintf("The secret %q could not be read to mask it in the log (%s); the code was not started.", secret.Name, codeOf(err)))
		state := "failed"
		if l.ctx.Err() != nil {
			state = "unknown"
		}
		// Who read it: the runner's own identity, or the deployment role of the secret's account.
		who, needs := "the runner's AWS identity", "the runner's role"
		if account, ok := l.otherSecretAccount(secret.ARN); ok {
			who, needs = "the deployment role of account "+account, "the deployment role of account "+account
		}
		if code := codeOf(err); code == "AccessDeniedException" || code == "AccessDenied" {
			l.env.Log("error", fmt.Sprintf("%s may not read the secret %q; check its IAM policy (for example a tag the policy requires on the secret).", capitalize(who), secret.Name))
			out := end(state, fmt.Sprintf("%s may not read the secret %q to mask it in the log: %s; check its IAM policy (for example a tag the policy requires on the secret)", who, secret.Name, code),
				resolve.ErrorDetail("secretsmanager:GetSecretValue", err)+"; "+needs+" needs secretsmanager:GetSecretValue on it")
			return "", &out
		}
		out := end(state, fmt.Sprintf("could not read the secret %q to mask it in the log: %s", secret.Name, codeOf(err)),
			resolve.ErrorDetail("secretsmanager:GetSecretValue", err)+"; "+needs+" needs secretsmanager:GetSecretValue on it")
		return "", &out
	}
	value := aws.ToString(got.SecretString)
	if got.SecretString == nil {
		l.env.Log("error", fmt.Sprintf("The secret %q is a binary secret; only text secrets can be used.", secret.Name))
		out := end("failed", fmt.Sprintf("the secret %q is not a text secret", secret.Name), "binary secrets cannot be given to a task as an environment variable")
		return "", &out
	}
	if len(value) < minSecretLength {
		l.env.Log("error", fmt.Sprintf("The secret %q is shorter than %d characters, which cannot be masked in the log; the code was not started.", secret.Name, minSecretLength))
		out := end("failed", fmt.Sprintf("the secret %q is shorter than %d characters", secret.Name, minSecretLength),
			"a value that short cannot be masked in the log without destroying it, so a step may not use it")
		return "", &out
	}
	return value, nil
}

// otherSecretAccount returns the account of a secret that is not in Yumdrake's
// own account: the one whose deployment role reads it.
func (l *leg) otherSecretAccount(arn string) (string, bool) {
	account, wellFormed := store.SecretARNAccount(arn)
	own := l.x.d.SecretsAccount
	if !wellFormed || own == "" || account == own {
		return "", false
	}
	return account, true
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
