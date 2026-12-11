package agent

import (
	"fmt"
	"strings"
	"testing"
)

// parseDeltas feeds the deltas through a parser that knows the given handles and returns the text and the handles asked for.
func parseDeltas(known map[string]int, deltas ...string) (string, []string) {
	var out strings.Builder
	var asked []string
	p := newCiteParser(func(handle string) (string, bool) {
		asked = append(asked, handle)
		n, ok := known[handle]
		if !ok {
			return "", false
		}
		return fmt.Sprintf("[%d]", n), true
	}, func(text string) { out.WriteString(text) })
	for _, d := range deltas {
		p.Write(d)
	}
	p.Close()
	return out.String(), asked
}

func TestCiteParserKnownHandle(t *testing.T) {
	got, asked := parseDeltas(map[string]int{"log:1:2:3": 1}, "failed at start-up [[log:1:2:3]].")
	if got != "failed at start-up [1]." || len(asked) != 1 {
		t.Fatalf("got %q asked %v", got, asked)
	}
}

func TestCiteParserUnknownHandleTakesTheSpaceBeforeIt(t *testing.T) {
	got, _ := parseDeltas(nil, "It failed [[run:9]]. Next.")
	if got != "It failed. Next." {
		t.Fatalf("got %q", got)
	}
}

func TestCiteMarkersSplitAcrossDeltasAtEveryPosition(t *testing.T) {
	const whole = "Start-up failed [[log:1:2:3]] and more [[run:9]] text."
	known := map[string]int{"log:1:2:3": 1}
	want, _ := parseDeltas(known, whole)
	if want != "Start-up failed [1] and more text." {
		t.Fatalf("whole-string result %q", want)
	}
	for i := 0; i <= len(whole); i++ {
		if got, _ := parseDeltas(known, whole[:i], whole[i:]); got != want {
			t.Fatalf("split at %d: got %q, want %q", i, got, want)
		}
		for j := i; j <= len(whole); j++ {
			if got, _ := parseDeltas(known, whole[:i], whole[i:j], whole[j:]); got != want {
				t.Fatalf("split at %d,%d: got %q, want %q", i, j, got, want)
			}
		}
	}
}

func TestCiteParserDropsAnUnclosedMarkerAtTheEnd(t *testing.T) {
	got, _ := parseDeltas(nil, "The cause [[run:4")
	if got != "The cause" {
		t.Fatalf("got %q", got)
	}
}

func TestCiteParserFlushesAnOverlongMarkerAsText(t *testing.T) {
	long := strings.Repeat("x", 400)
	got, asked := parseDeltas(nil, "a [["+long+"]] b")
	if got != "a [["+long+"]] b" || len(asked) != 0 {
		t.Fatalf("got %q asked %v", got, asked)
	}
	got, _ = parseDeltas(nil, "a [["+long[:200], long[200:], " end")
	if got != "a [["+long+" end" {
		t.Fatalf("unclosed overlong marker: got %q", got)
	}
}

func TestCiteParserKeepsSingleBracketsAndTrailingSpaces(t *testing.T) {
	got, _ := parseDeltas(nil, "list [1] and [a", "b] done ")
	if got != "list [1] and [ab] done " {
		t.Fatalf("got %q", got)
	}
}
