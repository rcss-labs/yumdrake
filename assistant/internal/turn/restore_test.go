package turn

import (
	"strings"
	"testing"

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
