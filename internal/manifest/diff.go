package manifest

import (
	"bytes"
	"sort"
	"strings"
)

// EnvKeyDiff compares two dotenv files and returns the names whose value was
// added, removed or changed. It never returns, logs or errors with a value.
//
// Lines are KEY=value with an optional "export " prefix; blank lines and
// "#" comments are ignored, quotes are not interpreted, the first "=" splits
// key from value, a key must match [A-Za-z_][A-Za-z0-9_.]*, and for a duplicated key the last line wins. A line that
// cannot be read as a key is ignored. A value that opens a quote it does not
// close on its line continues on the following lines, which are skipped up to
// the closing quote, and a line whose text after the first "=" is only "="
// characters (base64 padding) is not a key. Names that look like values are
// counted in Hidden and left out of the lists (see DisplayKeys).
func EnvKeyDiff(previous, next []byte) KeyDiff {
	before, after := parseEnv(previous), parseEnv(next)
	diff := KeyDiff{Added: []string{}, Removed: []string{}, Changed: []string{}}
	var added, removed, changed []string
	for key, value := range after {
		old, existed := before[key]
		switch {
		case !existed:
			added = append(added, key)
		case old != value:
			changed = append(changed, key)
		}
	}
	for key := range before {
		if _, stillThere := after[key]; !stillThere {
			removed = append(removed, key)
		}
	}
	for _, list := range []struct {
		names []string
		into  *[]string
	}{{added, &diff.Added}, {removed, &diff.Removed}, {changed, &diff.Changed}} {
		shown, hidden := DisplayKeys(list.names)
		*list.into = append(*list.into, shown...)
		diff.Hidden += hidden
	}
	sort.Strings(diff.Added)
	sort.Strings(diff.Removed)
	sort.Strings(diff.Changed)
	return diff
}

// DisplayKeys splits names into those safe to show and a count of those that
// look like values: longer than 64 characters, or 20 or more characters with
// no "_" and no "." that mix a lower-case letter, an upper-case letter and a
// digit (an encoded token that was pasted into a file).
func DisplayKeys(keys []string) (shown []string, hidden int) {
	shown = []string{}
	for _, key := range keys {
		if looksLikeValue(key) {
			hidden++
			continue
		}
		shown = append(shown, key)
	}
	return shown, hidden
}

func looksLikeValue(key string) bool {
	if len(key) > 64 {
		return true
	}
	if len(key) < 20 || strings.ContainsAny(key, "_.") {
		return false
	}
	var lower, upper, digit bool
	for i := 0; i < len(key); i++ {
		switch c := key[i]; {
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= '0' && c <= '9':
			digit = true
		}
	}
	return lower && upper && digit
}

func parseEnv(content []byte) map[string]string {
	values := map[string]string{}
	var openQuote byte // the quote of a value that continues on later lines
	var openKey string
	for _, line := range bytes.Split(content, []byte("\n")) {
		text := strings.TrimSpace(string(line)) // also drops a trailing \r
		if openQuote != 0 {
			values[openKey] += "\n" + text // kept only to notice a change; never shown
			if closesQuote(text, openQuote) {
				openQuote = 0
			}
			continue
		}
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(text, "export "); ok {
			text = strings.TrimSpace(rest)
		}
		key, value, found := strings.Cut(text, "=")
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value) // a space after "=" must not hide a quote or padding
		if !found || !validEnvKey(key) {
			continue
		}
		if value != "" && strings.Trim(value, "=") == "" {
			continue
		}
		if value != "" && (value[0] == '"' || value[0] == '\'') && !closesQuote(value[1:], value[0]) {
			openQuote, openKey = value[0], key
		}
		values[key] = value
	}
	return values
}

// closesQuote reports whether text holds the closing quote; a backslash
// escapes the quote inside a double-quoted value.
func closesQuote(text string, quote byte) bool {
	for i := 0; i < len(text); i++ {
		switch {
		case text[i] == '\\' && quote == '"':
			i++
		case text[i] == quote:
			return true
		}
	}
	return false
}

// validEnvKey accepts only [A-Za-z_][A-Za-z0-9_.]*, so stray or continuation
// lines (pasted secrets, base64 padding) are never reported as key names.
func validEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_'
		digitOrDot := c >= '0' && c <= '9' || c == '.'
		if !letter && (i == 0 || !digitOrDot) {
			return false
		}
	}
	return true
}
