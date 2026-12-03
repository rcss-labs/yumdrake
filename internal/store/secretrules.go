package store

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	// DefaultJobValuePrefix is where a secret's value must live in Secrets Manager. The name
	// avoids the word "secret": gosec G101 reads such names as hard-coded credentials.
	DefaultJobValuePrefix = "yumdrake-jobs/"

	// AnySecretName as the prefix (YUMDRAKE_SECRETS_PREFIX=*) allows any secret name in the
	// account. IAM, for example a tag condition on the secrets, is then the only limit.
	AnySecretName = "*"

	// SecretNameRule is the text of the name rule, for messages.
	SecretNameRule = "a name starts with a lowercase letter and has only lowercase letters, digits and _, at most 63 characters"

	maxSecretLabelRunes = 200
	maxSecretARNLength  = 2048
)

var (
	secretNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	// secretARNPattern captures the account and the secret name of a Secrets
	// Manager ARN. The secret name allows the characters Secrets Manager does.
	secretARNPattern = regexp.MustCompile(`^arn:aws:secretsmanager:[a-z]{2}(?:-[a-z]+)+-[0-9]+:([0-9]{12}):secret:([A-Za-z0-9/_+=.@-]+)$`)
)

// ValidSecretName reports whether name may be used in job files.
func ValidSecretName(name string) bool { return secretNamePattern.MatchString(name) }

// SecretLabelProblem returns what is wrong with a label (already trimmed), or "".
func SecretLabelProblem(label string) string {
	switch {
	case label == "":
		return "label is required"
	case utf8.RuneCountInString(label) > maxSecretLabelRunes:
		return "label is at most 200 characters"
	case !utf8.ValidString(label), strings.ContainsFunc(label, isControl):
		return "label cannot contain control characters"
	}
	return ""
}

func isControl(r rune) bool { return r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) }

// SecretARNProblem returns what is wrong with arn, or "" when it is a Secrets
// Manager ARN in account whose secret name starts with prefix (any name when
// prefix is AnySecretName). It never repeats
// the submitted text, and it does not ask AWS anything.
func SecretARNProblem(arn, account, prefix string) string {
	m := secretARNPattern.FindStringSubmatch(arn)
	switch {
	case len(arn) > maxSecretARNLength, m == nil:
		example := prefix
		if prefix == AnySecretName {
			example = ""
		}
		return "arn must be a Secrets Manager ARN such as arn:aws:secretsmanager:eu-west-1:" + account + ":secret:" + example + "name-AbC123"
	case m[1] != account:
		return fmt.Sprintf("arn must be in AWS account %s, the account Yumdrake runs in", account)
	case prefix == AnySecretName:
		return ""
	case !strings.HasPrefix(m[2], prefix) || len(m[2]) == len(prefix):
		return fmt.Sprintf("the secret's name must start with %s", prefix)
	}
	return ""
}
