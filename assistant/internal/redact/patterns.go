package redact

import (
	"net/netip"
	"regexp"
	"strings"
)

// Credential shapes: removed whatever the policy says and never stored.
var (
	pemBlock      = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]+-----.*?(?:-----END [A-Z0-9 ]+-----|\z)`)
	awsKeyID      = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	yumdrakeToken = regexp.MustCompile(`ymd_[A-Za-z0-9_-]{43,}`)
	authHeader    = regexp.MustCompile(`(?i)(authorization:[ \t]*)(?:(?:bearer|basic)[ \t]+)?[^\s"',;]+`)
	bareBearer    = regexp.MustCompile(`(?i)\bbearer[ \t]+[A-Za-z0-9._~+/=-]{16,}`)
)

// Masked kinds.
var (
	arnAccount  = regexp.MustCompile(`(arn:aws[a-z-]*:[a-z0-9-]+:[a-z0-9-]*:)(\d{12})(:)`)
	emailAddr   = regexp.MustCompile(`[A-Za-z0-9_.%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`)
	hostCandi   = regexp.MustCompile(`[A-Za-z0-9_](?:[A-Za-z0-9_-]*[A-Za-z0-9_])?(?:\.[A-Za-z0-9_](?:[A-Za-z0-9_-]*[A-Za-z0-9_])?)+`)
	ipv4Candi   = regexp.MustCompile(`\d{1,3}(?:\.\d{1,3}){3}`)
	ipv6Candi   = regexp.MustCompile(`[0-9A-Fa-f:.]*:[0-9A-Fa-f:.]*`)
	accountID   = regexp.MustCompile(`\d{12}`)
	placeholder = regexp.MustCompile(`(?:host|ip|acct|mail)-\d+`)

	// placeholderShaped reports whether a text already contains something that looks like a placeholder.
	placeholderShaped = placeholder
)

// fileExtensions end names that are files, not hosts (billing.env, config.prod.yaml).
var fileExtensions = setOf("env", "yaml", "yml", "json", "md", "txt", "go", "ts", "tsx", "js", "jsx", "mjs", "sh", "py",
	"sql", "log", "conf", "cfg", "ini", "toml", "tf", "tfvars", "xml", "html", "css", "lock", "mod", "sum", "csv", "pem",
	"crt", "key", "zip", "gz", "tar", "tgz", "png", "jpg", "svg", "pdf", "rb", "java", "kt", "rs", "c", "h", "cpp", "hcl")

// hostSuffixes are the final labels that make even a two-label name (example.com) a host.
var hostSuffixes = setOf("com", "net", "org", "io", "dev", "internal", "local", "lan", "corp", "cloud", "edu", "gov",
	"co", "app", "ai", "il", "uk", "de", "eu", "us", "info", "biz", "xyz", "amazonaws")

func setOf(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, item := range items {
		m[item] = true
	}
	return m
}

// looksLikeHost decides whether a dotted token is a hostname rather than a version, file name or number.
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

func isWordByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_' || b == '-'
}

// standsAlone reports whether s[start:end] is not glued to word characters on either side.
func standsAlone(s string, start, end int) bool {
	return (start == 0 || !isWordByte(s[start-1])) && (end == len(s) || !isWordByte(s[end]))
}

func validIPv4(token string) bool {
	addr, err := netip.ParseAddr(token)
	return err == nil && addr.Is4()
}

func validIPv6(token string) bool {
	addr, err := netip.ParseAddr(token)
	return err == nil && addr.Is6() && strings.ContainsAny(token, "0123456789abcdefABCDEF")
}
