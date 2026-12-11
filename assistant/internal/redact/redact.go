package redact

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const credentialRemoved = "[credential removed]" //nolint:gosec // the marker text, not a credential

// R masks sensitive values with stable placeholders and restores them. It is safe for concurrent use.
type R struct {
	mu          sync.Mutex
	placeholder map[string]string // kind + "\x00" + value -> placeholder
	original    map[string]string // placeholder -> value
	counters    map[string]int    // kind -> highest number used
	entries     []Entry
}

var _ Redactor = (*R)(nil)

// New returns a redactor that continues from entries stored with the conversation.
func New(entries []Entry) *R {
	r := &R{placeholder: map[string]string{}, original: map[string]string{}, counters: map[string]int{}}
	for _, e := range entries {
		r.placeholder[e.Kind+"\x00"+e.Value] = e.Placeholder
		r.original[e.Placeholder] = e.Value
		r.entries = append(r.entries, e)
		if n, err := strconv.Atoi(strings.TrimPrefix(e.Placeholder, e.Kind+"-")); err == nil && n > r.counters[e.Kind] {
			r.counters[e.Kind] = n
		}
	}
	return r
}

// Credentials removes credential-shaped strings only.
func (r *R) Credentials(s string) string {
	s = pemBlock.ReplaceAllLiteralString(s, credentialRemoved)
	s = awsKeyID.ReplaceAllLiteralString(s, credentialRemoved)
	s = yumdrakeToken.ReplaceAllLiteralString(s, credentialRemoved)
	s = authHeader.ReplaceAllString(s, "${1}"+credentialRemoved)
	return bareBearer.ReplaceAllLiteralString(s, credentialRemoved)
}

// Text removes credentials, then masks accounts, emails, hosts and addresses.
func (r *R) Text(s string) string {
	s = r.Credentials(s)
	s = replaceSubmatch(arnAccount, s, func(m []string) string { return m[1] + r.mask("acct", m[2]) + m[3] })
	s = emailAddr.ReplaceAllStringFunc(s, func(m string) string { return r.mask("mail", m) })
	s = replaceChecked(hostCandi, s, looksLikeHost, "host", r)
	s = replaceChecked(ipv4Candi, s, validIPv4, "ip", r)
	s = replaceChecked(ipv6Candi, s, validIPv6, "ip", r)
	return replaceChecked(accountID, s, func(m string) bool { return len(m) == 12 }, "acct", r)
}

// Value masks every string inside maps and slices; map keys are left alone. The input is not modified.
func (r *R) Value(v any) any {
	switch t := v.(type) {
	case string:
		return r.Text(t)
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = r.Value(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, item := range t {
			out[k] = r.Value(item)
		}
		return out
	case []string:
		out := make([]string, len(t))
		for i, item := range t {
			out[i] = r.Text(item)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(t))
		for k, item := range t {
			out[k] = r.Text(item)
		}
		return out
	default:
		return v
	}
}

// Restore puts real values back for whole placeholders; host-1 inside host-12 or ip-10-0-3-17 is not touched.
func (r *R) Restore(s string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out strings.Builder
	last := 0
	for _, loc := range placeholder.FindAllStringIndex(s, -1) {
		if !standsAlone(s, loc[0], loc[1]) {
			continue
		}
		if value, ok := r.original[s[loc[0]:loc[1]]]; ok {
			out.WriteString(s[last:loc[0]])
			out.WriteString(value)
			last = loc[1]
		}
	}
	out.WriteString(s[last:])
	return out.String()
}

// Entries returns the map in the order the placeholders were made.
func (r *R) Entries() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Entry(nil), r.entries...)
}

func (r *R) mask(kind, value string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := kind + "\x00" + value
	if p, ok := r.placeholder[key]; ok {
		return p
	}
	r.counters[kind]++
	p := kind + "-" + strconv.Itoa(r.counters[kind])
	r.placeholder[key] = p
	r.original[p] = value
	r.entries = append(r.entries, Entry{Placeholder: p, Kind: kind, Value: value})
	return p
}

// replaceChecked masks the candidates that stand alone and pass accept; trailing dots and colons stay in the text.
func replaceChecked(re *regexp.Regexp, s string, accept func(string) bool, kind string, r *R) string {
	var out strings.Builder
	last := 0
	for _, loc := range re.FindAllStringIndex(s, -1) {
		start, end := loc[0], loc[1]
		for end > start && (s[end-1] == '.' || s[end-1] == ':') && !strings.HasSuffix(s[start:end], "::") {
			end--
		}
		if end <= start || !standsAlone(s, start, end) || !accept(s[start:end]) {
			continue
		}
		out.WriteString(s[last:start])
		out.WriteString(r.mask(kind, s[start:end]))
		last = end
	}
	out.WriteString(s[last:])
	return out.String()
}

func replaceSubmatch(re *regexp.Regexp, s string, repl func([]string) string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string { return repl(re.FindStringSubmatch(m)) })
}
