package redact

import (
	"reflect"
	"strings"
	"testing"
)

const removed = "[credential removed]"

var maskCases = []struct{ in, want string }{
	{"db-prod-3.internal.example.com", "host-1"},
	{"ip-10-0-3-17.eu-central-1.compute.internal", "host-2"},
	{"10.0.3.17", "ip-1"},
	{"2001:db8::1", "ip-2"},
	{"dana.katz@example.com", "mail-1"},
	{"account 123456789012 is", "account acct-1 is"},
	{"arn:aws:ecs:eu-central-1:123456789012:service/prod/billing", "arn:aws:ecs:eu-central-1:acct-1:service/prod/billing"},
}

func TestMasks(t *testing.T) {
	r := New(nil)
	for _, c := range maskCases {
		if got := r.Text(c.in); got != c.want {
			t.Errorf("Text(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

var credentialCases = []struct{ in, want string }{
	{"AKIAIOSFODNN7EXAMPLE", removed},
	{"ymd_" + strings.Repeat("aB3-_", 8) + "xyz", removed},
	{"Authorization: Bearer abc.def.ghi", "Authorization: " + removed},
	{"-----BEGIN RSA PRIVATE KEY-----\nMIIEow\nabc\n-----END RSA PRIVATE KEY-----", removed},
	{"before -----BEGIN PRIVATE KEY-----\nMIIEow unterminated", "before " + removed},
}

func TestCredentialsAlways(t *testing.T) {
	for _, c := range credentialCases {
		r := New(nil)
		if got := r.Credentials(c.in); got != c.want {
			t.Errorf("Credentials(%q) = %q, want %q", c.in, got, c.want)
		}
		if got := r.Text(c.in); got != c.want {
			t.Errorf("Text(%q) = %q, want %q", c.in, got, c.want)
		}
		if len(r.Entries()) != 0 {
			t.Errorf("credential reached the map: %v", r.Entries())
		}
		if got := r.Restore(removed); got != removed {
			t.Errorf("Restore changed the removal marker: %q", got)
		}
	}
}

func TestLeavesAlone(t *testing.T) {
	r := New(nil)
	for _, s := range []string{
		"billing", "staging", "deploy-backend", "#4812", "PAYMENT_WEBHOOK_SECRET", "2.31.0", "v1.2.3",
		"billing.env", "services/billing.yaml", "sha256:9be1c0ffee", "14:04:33", "1234567890123",
		"DB_POOL_MAX 20 → 80", "copy-config", "ecs-deploy",
	} {
		if got := r.Text(s); got != s {
			t.Errorf("Text(%q) = %q, want unchanged", s, got)
		}
	}
}

func TestStablePlaceholders(t *testing.T) {
	r := New(nil)
	if got := r.Text("a.example.com and a.example.com"); got != "host-1 and host-1" {
		t.Errorf("same value twice: %q", got)
	}
	if got := r.Text("again a.example.com then b.example.com"); got != "again host-1 then host-2" {
		t.Errorf("second call: %q", got)
	}
}

func TestRestore(t *testing.T) {
	r := New(nil)
	for _, c := range maskCases {
		if got := r.Restore(r.Text(c.in)); got != c.in {
			t.Errorf("round trip of %q gave %q", c.in, got)
		}
	}
	r = New([]Entry{{"host-1", "host", "a.example.com"}})
	if got := r.Restore("host-12"); got != "host-12" {
		t.Errorf("Restore(host-12) = %q", got)
	}
	if got := r.Restore("see host-1, host-12."); got != "see a.example.com, host-12." {
		t.Errorf("whole placeholders only: %q", got)
	}
}

func TestContinuesFromStoredEntries(t *testing.T) {
	r := New([]Entry{{"host-3", "host", "a.example.com"}})
	if got := r.Text("a.example.com"); got != "host-3" {
		t.Errorf("stored value: %q", got)
	}
	if got := r.Text("b.example.com"); got != "host-4" {
		t.Errorf("new value: %q", got)
	}
	want := []Entry{{"host-3", "host", "a.example.com"}, {"host-4", "host", "b.example.com"}}
	if got := r.Entries(); !reflect.DeepEqual(got, want) {
		t.Errorf("Entries = %v, want %v", got, want)
	}
}

func TestValueWalksStructures(t *testing.T) {
	r := New(nil)
	in := map[string]any{
		"a.example.com": "keep key",
		"list":          []any{"10.0.3.17", map[string]any{"deep": "x@example.com"}, 7, true},
		"plain":         "db-prod-3.internal.example.com",
	}
	got := r.Value(in)
	want := map[string]any{
		"a.example.com": "keep key",
		"list":          []any{"ip-1", map[string]any{"deep": "mail-1"}, 7, true},
		"plain":         "host-1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Value = %#v, want %#v", got, want)
	}
	if in["plain"] != "db-prod-3.internal.example.com" {
		t.Error("Value mutated its input")
	}
}

func TestCredentialsModeMasksNothingElse(t *testing.T) {
	r := New(nil)
	if got := r.Credentials("10.0.3.17 AKIAIOSFODNN7EXAMPLE"); got != "10.0.3.17 "+removed {
		t.Errorf("got %q", got)
	}
}

func FuzzRestoreRoundTrip(f *testing.F) {
	for _, c := range maskCases {
		f.Add(c.in)
	}
	for _, c := range credentialCases {
		f.Add(c.in)
	}
	f.Add("see 10.0.3.17 and host-1 for a.b.example.com")
	f.Fuzz(func(t *testing.T, s string) {
		r := New(nil)
		masked := r.Text(s)
		if strings.Contains(masked, removed) || strings.Contains(s, removed) || placeholderShaped.MatchString(s) {
			return
		}
		if got := r.Restore(masked); got != s {
			t.Fatalf("Restore(Text(%q)) = %q (masked %q)", s, got, masked)
		}
	})
}
