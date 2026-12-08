package httprequest

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

const (
	// minSecretLength is the shortest value that can be masked: a shorter one
	// would destroy every text it is found in.
	minSecretLength = 4
	mask            = "***"
	// secretReadTimeout bounds the reads of the step's secrets, which happen
	// before anything is sent.
	secretReadTimeout = 30 * time.Second
)

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// hasControl says whether text holds a line break or another control character.
func hasControl(text string) bool {
	return strings.ContainsFunc(text, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// prepare checks what the plan pinned once more (the runner trusts the plan, but
// the plan is data), reads the step's secrets and builds the mask for the
// answer. It runs before the request is intended, so everything that can be
// refused is refused while nothing has been sent.
func (l *leg) prepare() *queue.Outcome {
	if out := l.checkRequest(); out != nil {
		return out
	}
	values, out := l.readSecrets()
	if out != nil {
		return out
	}
	l.secretHeaders = values
	for _, secret := range l.plan.Secrets {
		l.env.Log("info", fmt.Sprintf("%s ← secret %s (masked in this log)", secret.Env, secret.Name))
	}
	l.mask = l.buildMask(values)
	return nil
}

// checkRequest refuses an address or a header the files could not have
// produced: the plan is re-checked here, because a leg trusts the manifest.
func (l *leg) checkRequest() *queue.Outcome {
	u, err := url.Parse(l.plan.URL)
	switch {
	case err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https"), u != nil && (u.User != nil || u.Fragment != ""):
		l.env.Log("error", "The plan's URL cannot be called; nothing was sent.")
		return failed("the URL of the plan is not an address http-request can call: nothing was sent", "")
	case u.Scheme == "http" && len(l.plan.Secrets) > 0:
		const message = "url must be an https address when the step sends secrets"
		l.env.Log("error", message+"; nothing was sent.")
		return failed(message+": nothing was sent", "")
	}
	for name, value := range l.plan.Headers {
		if !headerName.MatchString(name) || hasControl(value) {
			l.env.Log("error", fmt.Sprintf("The header %q cannot be sent; nothing was sent.", name))
			return failed(fmt.Sprintf("the header %q cannot be sent: nothing was sent", name), "")
		}
	}
	for _, secret := range l.plan.Secrets {
		if !headerName.MatchString(secret.Env) {
			l.env.Log("error", fmt.Sprintf("The header %q cannot be sent; nothing was sent.", secret.Env))
			return failed(fmt.Sprintf("the header %q cannot be sent: nothing was sent", secret.Env), "")
		}
	}
	return nil
}

// readSecrets reads each secret of the step once, with the runner's identity.
// A value that cannot be sent as a header, or cannot be masked, is refused with
// nothing sent. Messages name the secret and the AWS error code, never a value.
func (l *leg) readSecrets() (map[string]string, *queue.Outcome) {
	values := make(map[string]string, len(l.plan.Secrets))
	for _, secret := range l.plan.Secrets {
		value, out := l.readSecret(secret.Name, secret.ARN)
		if out != nil {
			return nil, out
		}
		values[secret.Env] = value
	}
	return values, nil
}

func (l *leg) readSecret(name, arn string) (string, *queue.Outcome) {
	region := regionOf(arn)
	if l.x.d.Secrets == nil || region == "" {
		l.env.Log("error", fmt.Sprintf("The secret %q cannot be read here; nothing was sent.", name))
		return "", failed(fmt.Sprintf("the secret %q cannot be read here: nothing was sent", name), "the runner has no Secrets Manager client or the pinned ARN is not a Secrets Manager ARN")
	}
	ctx, cancel := context.WithTimeout(l.ctx, secretReadTimeout)
	defer cancel()
	got, err := l.x.d.Secrets.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(arn)},
		func(o *secretsmanager.Options) { o.Region = region })
	if err != nil {
		code := resolve.ErrorCode(err)
		if code == "" {
			code = "RequestFailed"
		}
		l.env.Log("error", fmt.Sprintf("The secret %q could not be read (%s); nothing was sent.", name, code))
		state := failed
		// A leg that was stopped (lease lost, shutdown) is not one a person should
		// re-run on the strength of our word, and the stop may be what cut the read:
		// unknown, though nothing was sent. A read refused while the leg lives is
		// failed, and nothing is intended yet, so Check again agrees.
		if l.ctx.Err() != nil {
			state = unknown
		}
		return "", state(fmt.Sprintf("could not read the secret %q: %s", name, code),
			resolve.ErrorDetail("secretsmanager:GetSecretValue", err)+"; the runner's role needs secretsmanager:GetSecretValue on it")
	}
	if got.SecretString == nil {
		l.env.Log("error", fmt.Sprintf("The secret %q is a binary secret; only text secrets can be used.", name))
		return "", failed(fmt.Sprintf("the secret %q is not a text secret", name), "binary secrets cannot be sent as a header")
	}
	value := *got.SecretString
	switch {
	case len(value) < minSecretLength:
		l.env.Log("error", fmt.Sprintf("The secret %q is shorter than %d characters, which cannot be masked; nothing was sent.", name, minSecretLength))
		return "", failed(fmt.Sprintf("secret %q is shorter than %d characters", name, minSecretLength), "a value that short cannot be masked without destroying the log, so a step may not use it")
	case hasControl(value):
		l.env.Log("error", fmt.Sprintf("The secret %q cannot be sent as a header; nothing was sent.", name))
		return "", failed(fmt.Sprintf("secret %q cannot be sent as a header: its value has a line break or a control character", name), "")
	}
	return value, nil
}

// regionOf returns the region of a Secrets Manager ARN.
func regionOf(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) < 7 || parts[2] != "secretsmanager" {
		return ""
	}
	return parts[3]
}

// buildMask returns the function that masks the step's own secret values and,
// when the run's secrets can be read, everyone else's. With Deps.Masker set and
// failing, no mask can be promised for the answer: l.withheld says it is not kept.
func (l *leg) buildMask(values map[string]string) func(string) string {
	needles := map[string]bool{}
	for _, value := range values {
		needles[value] = true
		// "Bearer abc": a server may echo only the token.
		if i := strings.LastIndexAny(value, " "); i >= 0 && len(value)-i-1 >= minSecretLength {
			needles[value[i+1:]] = true
		}
	}
	ordered := make([]string, 0, len(needles))
	for needle := range needles {
		ordered = append(ordered, needle)
	}
	sort.Slice(ordered, func(i, j int) bool {
		return len(ordered[i]) > len(ordered[j]) || len(ordered[i]) == len(ordered[j]) && ordered[i] < ordered[j]
	})
	own := func(text string) string {
		for _, needle := range ordered {
			text = strings.ReplaceAll(text, needle, mask)
		}
		return text
	}
	if l.x.d.Masker == nil {
		return own
	}
	run, err := l.x.d.Masker(l.ctx, l.task.Run.Manifest)
	if err != nil {
		l.withheld = true
		return own
	}
	if run == nil {
		return own
	}
	return func(text string) string { return run(own(text)) }
}
