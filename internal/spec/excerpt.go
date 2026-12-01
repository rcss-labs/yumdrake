package spec

import (
	"errors"
	"regexp/syntax"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Problem messages can reach people who may not read the file they came from:
// registering a job answers with the problems of whatever file was named. So a
// message never carries more of the file than a short, single-line excerpt.
const (
	// maxExcerptRunes is the longest quoted value a message keeps.
	maxExcerptRunes = 60
	// maxMessageRunes bounds a whole message, whatever it was built from.
	maxMessageRunes = 1000
)

// excerpt quotes s for a message: control characters escaped, at most
// maxExcerptRunes of it, with "..." when it was cut.
func excerpt(s string) string {
	return strconv.Quote(cutRunes(s, maxExcerptRunes))
}

// cutRunes keeps the first limit runes of s and marks a cut with "...".
func cutRunes(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit]) + "..."
}

// boundMessage makes a finished message safe to hand out: every double-quoted
// or backquoted span (what %q and library errors put around file text) is cut
// to maxExcerptRunes, control characters outside quotes become spaces, and the
// whole is cut to maxMessageRunes.
func boundMessage(message string) string {
	var out strings.Builder
	runes := []rune(message)
	for i := 0; i < len(runes); i++ {
		quote := runes[i]
		if quote != '"' && quote != '`' {
			out.WriteRune(visible(runes[i]))
			continue
		}
		end := i + 1
		for end < len(runes) && runes[end] != quote {
			if runes[end] == '\\' && quote == '"' {
				end++
			}
			end++
		}
		end = min(end, len(runes))
		span := runes[i+1 : end]
		out.WriteRune(quote)
		if len(span) > maxExcerptRunes {
			span = trimPartialEscape(span[:maxExcerptRunes])
			out.WriteString(string(span))
			out.WriteString("...")
		} else {
			for _, r := range span {
				out.WriteRune(visible(r))
			}
		}
		if end < len(runes) {
			out.WriteRune(quote)
		}
		i = end
	}
	return cutRunes(out.String(), maxMessageRunes)
}

// trimPartialEscape drops a backslash escape the cut may have split.
func trimPartialEscape(span []rune) []rune {
	for back := 1; back <= 10 && back <= len(span); back++ {
		if span[len(span)-back] == '\\' {
			return span[:len(span)-back]
		}
	}
	return span
}

// visible turns a control character into a space so a message stays one line.
func visible(r rune) rune {
	if unicode.IsControl(r) {
		return ' '
	}
	return r
}

// regexpProblem says what is wrong with a pattern without repeating it, the
// way the regexp package's own message does.
func regexpProblem(err error) string {
	var syntaxError *syntax.Error
	if errors.As(err, &syntaxError) {
		return string(syntaxError.Code)
	}
	return "it does not compile"
}
