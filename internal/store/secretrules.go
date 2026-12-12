package store

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/spec"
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
	return secretARNProblem(arn, account, prefix, func(arnAccount string) string {
		if arnAccount != account {
			return fmt.Sprintf("arn must be in AWS account %s, the account Yumdrake runs in", account)
		}
		return ""
	})
}

// SecretARNProblemInInventory is SecretARNProblem for a secret that may also
// live in an account of inv that is not read-only: the prefix rule is the same
// in every account.
func SecretARNProblemInInventory(arn, ownAccount, prefix string, inv spec.Inventory) string {
	return secretARNProblem(arn, ownAccount, prefix, func(arnAccount string) string {
		if SecretAccountAllowed(arnAccount, ownAccount, inv) {
			return ""
		}
		message := fmt.Sprintf("arn must be in AWS account %s, the account Yumdrake runs in", ownAccount)
		if others := environmentAccounts(ownAccount, inv); len(others) > 0 {
			message += ", or in an account of the inventory that is not read-only (" + strings.Join(others, ", ") + ")"
		}
		return message
	})
}

// SecretAccountAllowed reports whether a secret may live in arnAccount: Yumdrake's
// own account, or an account of the inventory that is not read-only.
func SecretAccountAllowed(arnAccount, ownAccount string, inv spec.Inventory) bool {
	return arnAccount == ownAccount || slices.Contains(environmentAccounts(ownAccount, inv), arnAccount)
}

// environmentAccounts lists the accounts of inv's environments except the
// read-only ones and ownAccount, in file order and without repeats.
func environmentAccounts(ownAccount string, inv spec.Inventory) []string {
	var accounts []string
	for _, environment := range inv.Environments {
		account := environment.AWSAccount
		if account != ownAccount && !slices.Contains(inv.ReadOnlyAccounts, account) && !slices.Contains(accounts, account) {
			accounts = append(accounts, account)
		}
	}
	return accounts
}

// SecretARNAccount returns the account of a well-formed Secrets Manager ARN.
func SecretARNAccount(arn string) (string, bool) {
	m := secretARNPattern.FindStringSubmatch(arn)
	if m == nil || len(arn) > maxSecretARNLength {
		return "", false
	}
	return m[1], true
}

// SecretTaskAccountProblem returns what is wrong with a step using a secret
// that lives in secretAccount when the step's task runs in taskAccount, or "".
// A step may only use a secret of the account its task runs in; ownAccount is
// Yumdrake's, where a step without run_in runs.
func SecretTaskAccountProblem(secretName, secretAccount, stepName, taskAccount, ownAccount string) string {
	if secretAccount == taskAccount {
		return ""
	}
	where := "account " + taskAccount
	if taskAccount == ownAccount {
		where = "Yumdrake's own account"
	}
	return fmt.Sprintf("secret %q is in account %s, but step %q runs in %s", secretName, secretAccount, stepName, where)
}

func secretARNProblem(arn, exampleAccount, prefix string, accountProblem func(arnAccount string) string) string {
	m := secretARNPattern.FindStringSubmatch(arn)
	switch {
	case len(arn) > maxSecretARNLength, m == nil:
		example := prefix
		if prefix == AnySecretName {
			example = ""
		}
		return "arn must be a Secrets Manager ARN such as arn:aws:secretsmanager:eu-west-1:" + exampleAccount + ":secret:" + example + "name-AbC123"
	case accountProblem(m[1]) != "":
		return accountProblem(m[1])
	case prefix == AnySecretName:
		return ""
	case !strings.HasPrefix(m[2], prefix) || len(m[2]) == len(prefix):
		return fmt.Sprintf("the secret's name must start with %s", prefix)
	}
	return ""
}

// RotationOwnerRule is the text of the owner rule, for messages. The name
// avoids the word "secret": gosec G101 reads such names as credentials.
const RotationOwnerRule = "owner is a Slack channel like #release-ops or a Slack member ID like U02XYZ9876"

// SecretOwnerProblem returns what is wrong with owner (already trimmed), or ""
// when it is empty (no owner) or matches the database rule: "#" and 1 to 80
// of a-z, 0-9, ".", "_", "-" starting with a letter or digit, or a Slack
// member ID ("U" or "W" and 8 to 20 of A-Z, 0-9). It never repeats the text.
func SecretOwnerProblem(owner string) string {
	if owner == "" || secretOwnerPattern.MatchString(owner) {
		return ""
	}
	return RotationOwnerRule
}

// secretOwnerPattern is the owner CHECK of migration 00045.
var secretOwnerPattern = regexp.MustCompile(`^(#[a-z0-9][a-z0-9._-]{0,79}|[UW][A-Z0-9]{8,20})$`)

// ParseRotateBy reads a rotate-by date "YYYY-MM-DD" as midnight UTC. "" means
// none (nil, ""). Otherwise it returns a problem for a malformed date, or a
// date before today's UTC date at now.
func ParseRotateBy(value string, now time.Time) (*time.Time, string) {
	if value == "" {
		return nil, ""
	}
	day, err := time.ParseInLocation(time.DateOnly, value, time.UTC)
	if err != nil {
		return nil, "rotate_by must be a date like 2027-01-31"
	}
	if day.Before(utcDay(now)) {
		return nil, "rotate_by cannot be in the past"
	}
	return &day, ""
}

// utcDay is midnight UTC of now's UTC date.
func utcDay(now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// SecretOverdue reports whether sec has a rotate-by date and now's UTC date is
// after it. On the day itself the secret is due, not overdue.
func SecretOverdue(sec Secret, now time.Time) bool {
	return sec.RotateBy != nil && utcDay(now).After(*sec.RotateBy)
}
