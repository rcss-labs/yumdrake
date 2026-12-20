package turn

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
)

func testEntries() []redact.Entry {
	return []redact.Entry{
		{Placeholder: "host-1", Kind: "host", Value: "db-prod-3.internal.example.com"},
		{Placeholder: "ip-12", Kind: "ip", Value: "10.1.2.3"},
		{Placeholder: "acct-3", Kind: "acct", Value: "123456789012"},
	}
}

const restoreSample = "host-1 failed at ip-12, account acct-3; host-1: ip-10-0-3-17 and xhost-1 stay; end host-"

func runRestorer(r redact.Redactor, parts ...string) string {
	restorer := NewRestorer(r)
	var out strings.Builder
	for _, part := range parts {
		out.WriteString(restorer.Push(part))
	}
	out.WriteString(restorer.Flush())
	return out.String()
}

func TestRestorerHandlesPlaceholdersSplitAcrossDeltas(t *testing.T) {
	r := redact.New(testEntries())
	want := r.Restore(restoreSample)
	if !strings.Contains(want, "db-prod-3.internal.example.com failed at 10.1.2.3") {
		t.Fatalf("test setup: restored sample = %q", want)
	}
	for i := 0; i <= len(restoreSample); i++ {
		if got := runRestorer(r, restoreSample[:i], restoreSample[i:]); got != want {
			t.Fatalf("split at %d: got %q, want %q", i, got, want)
		}
		for j := i; j <= len(restoreSample); j++ {
			if got := runRestorer(r, restoreSample[:i], restoreSample[i:j], restoreSample[j:]); got != want {
				t.Fatalf("split at %d,%d: got %q, want %q", i, j, got, want)
			}
		}
	}
}

func TestRestorerFlushEmitsAHeldFragmentAsItIs(t *testing.T) {
	restorer := NewRestorer(redact.New(testEntries()))
	if got := restorer.Push("down: host-"); got != "down: " {
		t.Fatalf("Push held back wrongly: %q", got)
	}
	if got := restorer.Flush(); got != "host-" {
		t.Fatalf("Flush = %q, want %q", got, "host-")
	}
	if got := restorer.Flush(); got != "" {
		t.Fatalf("second Flush = %q, want empty", got)
	}
}

func TestRestorerSendsPlainTextWithoutDelay(t *testing.T) {
	restorer := NewRestorer(redact.New(testEntries()))
	if got := restorer.Push("The deploy finished. "); got != "The deploy finished. " {
		t.Fatalf("plain text delayed: %q", got)
	}
}

// TestRestorerNeverSplitsACharacter streams text split at every byte, including inside multi-byte characters, and
// requires every delta to be valid UTF-8 and the whole to equal the input.
func TestRestorerNeverSplitsACharacter(t *testing.T) {
	r := redact.New(testEntries())
	for _, text := range []string{"1–2 December", "שלום עולם", "done 🚀 ok", "host-1 – ip-12 “quoted” host-1–x"} {
		want := r.Restore(text)
		for i := 0; i <= len(text); i++ {
			if !utf8.RuneStart(text[min(i, len(text)-1)]) {
				continue // deltas from the model are whole characters
			}
			restorer := NewRestorer(r)
			var out strings.Builder
			for _, part := range []string{text[:i], text[i:]} {
				piece := restorer.Push(part)
				if !utf8.ValidString(piece) {
					t.Fatalf("%q split at %d: delta %q is not valid UTF-8", text, i, piece)
				}
				out.WriteString(piece)
			}
			tail := restorer.Flush()
			if !utf8.ValidString(tail) {
				t.Fatalf("%q split at %d: flush %q is not valid UTF-8", text, i, tail)
			}
			out.WriteString(tail)
			if out.String() != want {
				t.Fatalf("%q split at %d: got %q, want %q", text, i, out.String(), want)
			}
		}
	}
}

func TestRestorerWholeCharactersAcrossDeltas(t *testing.T) {
	r := redact.New(testEntries())
	restorer := NewRestorer(r)
	var got []string
	for _, part := range []string{"1–", "2 December", " שלו", "ם 🚀", " host-1"} {
		got = append(got, restorer.Push(part))
	}
	got = append(got, restorer.Flush())
	if joined := strings.Join(got, ""); joined != "1–2 December שלום 🚀 db-prod-3.internal.example.com" {
		t.Errorf("joined = %q (deltas %q)", joined, got)
	}
}

// A multi-byte character is a word boundary, so a placeholder right after one is restored; one after a letter is not.
func TestRestorerPlaceholderAfterMultiByteCharacter(t *testing.T) {
	r := redact.New(testEntries())
	if got := runRestorer(r, "–", "host-1 end"); got != "–db-prod-3.internal.example.com end" {
		t.Errorf("after a dash: got %q", got)
	}
	if got := runRestorer(r, "x", "host-1 end"); got != "xhost-1 end" {
		t.Errorf("after a letter: got %q", got)
	}
}
