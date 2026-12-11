package tools

import "fmt"

// Caps on what one tool result may hold, ported from integrations/hermes/yumdrake/shaping.py.
const (
	MaxDetailChars      = 400
	MaxFailures         = 10
	MaxProblems         = 5
	MaxSteps            = 40
	MaxVersionsPerGroup = 5
	MaxEndedFreezes     = 10
	MaxLocks            = 20
	MaxListRows         = 50
	MaxLogLines         = 120
)

// Clip shortens text longer than limit characters and says how much was cut.
func Clip(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return fmt.Sprintf("%s… (clipped, %d more characters)", string(runes[:limit]), len(runes)-limit)
}

// Pick copies the named keys of source; a missing key is present with a nil value.
func Pick(source map[string]any, keys ...string) map[string]any {
	picked := make(map[string]any, len(keys))
	for _, key := range keys {
		picked[key] = source[key]
	}
	return picked
}

// CapList keeps the first limit items; note says "showing <limit> of <n>" when items were left out, else "".
func CapList[T any](items []T, limit int) (kept []T, note string) {
	if len(items) <= limit {
		return items, ""
	}
	return items[:limit], fmt.Sprintf("showing %d of %d", limit, len(items))
}
