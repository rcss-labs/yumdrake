package handoff

import (
	"net/netip"
	"regexp"
	"strconv"
	"strings"
)

// The assistant service has its own, richer redactor, but it is another module
// and the two share no code. This is the part of it a handoff needs: credentials
// are removed and accounts, emails, hosts and addresses get stable placeholders
// (ip-1, host-2) that are the same everywhere in one bundle.

const credentialRemoved = "[credential removed]" //nolint:gosec // the marker text, not a credential

var (
	pemBlock      = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]+-----.*?(?:-----END [A-Z0-9 ]+-----|\z)`)
	awsKeyID      = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	yumdrakeToken = regexp.MustCompile(`ymd_[A-Za-z0-9_-]{43,}`)
	authHeader    = regexp.MustCompile(`(?i)(authorization:[ \t]*)(?:(?:bearer|basic)[ \t]+)?[^\s"',;]+`)
	bareBearer    = regexp.MustCompile(`(?i)\bbearer[ \t]+[A-Za-z0-9._~+/=-]{16,}`)

	arnAccount = regexp.MustCompile(`(arn:aws[a-z-]*:[a-z0-9-]+:[a-z0-9-]*:)(\d{12})(:)`)
	emailAddr  = regexp.MustCompile(`[A-Za-z0-9_.%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
	hostCandi  = regexp.MustCompile(`[A-Za-z0-9_](?:[A-Za-z0-9_-]*[A-Za-z0-9_])?(?:\.[A-Za-z0-9_](?:[A-Za-z0-9_-]*[A-Za-z0-9_])?)+`)
	ipv4Candi  = regexp.MustCompile(`\d{1,3}(?:\.\d{1,3}){3}`)
	accountID  = regexp.MustCompile(`\b\d{12}\b`)
)

// fileExtensions end names that are files, not hosts (billing.env, config.prod.yaml).
var fileExtensions = setOf("env", "yaml", "yml", "json", "md", "txt", "go", "ts", "tsx", "js", "jsx", "sh", "py", "sql", "log",
	"conf", "cfg", "ini", "toml", "tf", "tfvars", "xml", "html", "css", "lock", "mod", "sum", "csv", "pem", "crt", "key", "zip", "gz", "tar")

// hostSuffixes are the final labels that make even a two-label name (example.com) a host.
var hostSuffixes = setOf("com", "net", "org", "io", "dev", "internal", "local", "lan", "corp", "cloud", "edu", "gov", "co", "app", "ai",
	"il", "uk", "de", "eu", "us", "info", "biz", "xyz", "amazonaws")

func setOf(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, item := range items {
		m[item] = true
	}
	return m
}

type redactor struct {
	placeholder map[string]string
	counters    map[string]int
}

func newRedactor() *redactor {
	return &redactor{placeholder: map[string]string{}, counters: map[string]int{}}
}

func (r *redactor) mask(kind, value string) string {
	key := kind + "\x00" + value
	if p, ok := r.placeholder[key]; ok {
		return p
	}
	r.counters[kind]++
	p := kind + "-" + strconv.Itoa(r.counters[kind])
	r.placeholder[key] = p
	return p
}

func (r *redactor) text(s string) string {
	s = pemBlock.ReplaceAllLiteralString(s, credentialRemoved)
	s = awsKeyID.ReplaceAllLiteralString(s, credentialRemoved)
	s = yumdrakeToken.ReplaceAllLiteralString(s, credentialRemoved)
	s = authHeader.ReplaceAllString(s, "${1}"+credentialRemoved)
	s = bareBearer.ReplaceAllLiteralString(s, credentialRemoved)
	s = arnAccount.ReplaceAllStringFunc(s, func(m string) string {
		parts := arnAccount.FindStringSubmatch(m)
		return parts[1] + r.mask("acct", parts[2]) + parts[3]
	})
	s = emailAddr.ReplaceAllStringFunc(s, func(m string) string { return r.mask("mail", m) })
	s = ipv4Candi.ReplaceAllStringFunc(s, func(m string) string {
		if addr, err := netip.ParseAddr(m); err == nil && addr.Is4() {
			return r.mask("ip", m)
		}
		return m
	})
	s = hostCandi.ReplaceAllStringFunc(s, func(m string) string {
		if looksLikeHost(m) {
			return r.mask("host", m)
		}
		return m
	})
	return accountID.ReplaceAllStringFunc(s, func(m string) string { return r.mask("acct", m) })
}

// looksLikeHost tells a hostname from a version, a file name or a number.
func looksLikeHost(token string) bool {
	labels := strings.Split(token, ".")
	last := strings.ToLower(labels[len(labels)-1])
	if fileExtensions[last] || allDigits(last) || len(last) < 2 {
		return false
	}
	hasLetters := false
	for _, label := range labels {
		if !allDigits(label) {
			hasLetters = true
		}
	}
	if !hasLetters {
		return false
	}
	return len(labels) >= 3 || hostSuffixes[last]
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return s != ""
}
