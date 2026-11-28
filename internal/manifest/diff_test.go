package manifest

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestEnvKeyDiff(t *testing.T) {
	cases := []struct {
		name           string
		previous, next string
		want           KeyDiff
	}{
		{"added", "A=1\n", "A=1\nB=2\n", KeyDiff{Added: []string{"B"}}},
		{"removed", "A=1\nB=2\n", "A=1\n", KeyDiff{Removed: []string{"B"}}},
		{"changed", "A=1\n", "A=2\n", KeyDiff{Changed: []string{"A"}}},
		{"unchanged", "A=1\nB=2\n", "B=2\nA=1\n", KeyDiff{}},
		{"comments and blanks ignored", "# c\n\nA=1\n", "A=1\n   # other\n\n", KeyDiff{}},
		{"commented key is not a key", "#A=1\n", "A=1\n", KeyDiff{Added: []string{"A"}}},
		{"export prefix", "export A=1\n", "A=1\nexport B=2\n", KeyDiff{Added: []string{"B"}}},
		{"export change", "export A=1\n", "export A=2\n", KeyDiff{Changed: []string{"A"}}},
		{"duplicate last wins", "A=1\nA=2\n", "A=2\n", KeyDiff{}},
		{"duplicate last wins changed", "A=2\nA=1\n", "A=2\n", KeyDiff{Changed: []string{"A"}}},
		{"crlf", "A=1\r\nB=2\r\n", "A=1\nB=2\n", KeyDiff{}},
		{"value containing equals", "URL=a=b\n", "URL=a=c\n", KeyDiff{Changed: []string{"URL"}}},
		{"value containing equals unchanged", "URL=a=b\n", "URL=a=b\n", KeyDiff{}},
		{"quotes not interpreted", "A=\"1\"\n", "A=1\n", KeyDiff{Changed: []string{"A"}}},
		{"unreadable lines ignored", "garbage\n=novalue\n", "also garbage\n", KeyDiff{}},
		{"words before equals are not a key", "A=1\n", "A=1\ntwo words=x\nmy password is hunter2=x\n", KeyDiff{}},
		{"base64 padding line is not a key", "", "abc/def+gh==\nA=1\n", KeyDiff{Added: []string{"A"}}},
		{"dotted and underscored keys are keys", "", "_A.b-not=1\nA_1.b=2\n", KeyDiff{Added: []string{"A_1.b"}}},
		{"key starting with digit is not a key", "", "1A=x\n", KeyDiff{}},
		{"empty value is a value", "A=\n", "A=x\n", KeyDiff{Changed: []string{"A"}}},
		{"sorted output", "", "Z=1\nB=1\nM=1\n", KeyDiff{Added: []string{"B", "M", "Z"}}},
		{"empty inputs", "", "", KeyDiff{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EnvKeyDiff([]byte(tc.previous), []byte(tc.next))
			if !reflect.DeepEqual(norm(got), norm(tc.want)) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// norm turns nil and empty slices into one form so tests compare names only.
func norm(d KeyDiff) KeyDiff {
	fix := func(s []string) []string {
		if len(s) == 0 {
			return nil
		}
		return s
	}
	return KeyDiff{Added: fix(d.Added), Removed: fix(d.Removed), Changed: fix(d.Changed)}
}

func TestEnvKeyDiffNeverContainsValues(t *testing.T) {
	values := []string{"hunter2-leak", "cGFkZGVk/pad+value==", "hunter2-old", "s3cr3t-new", "tok=en/with=equals", "added-secret-value", "removed-secret-value"}
	previous := "PASSWORD=hunter2-old\nTOKEN=tok=en/with=equals\nGONE=removed-secret-value\nSAME=tok=en/with=equals\n"
	next := "PASSWORD=s3cr3t-new\nTOKEN=tok=en/with=equals\nFRESH=added-secret-value\nSAME=tok=en/with=equals\nmy password is hunter2-leak=x\ncGFkZGVk/pad+value==\n"

	got := EnvKeyDiff([]byte(previous), []byte(next))
	if len(got.Added) != 1 || len(got.Removed) != 1 || len(got.Changed) != 1 {
		t.Fatalf("fixture did not exercise all three lists: %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range values {
		if strings.Contains(string(raw), v) {
			t.Fatalf("diff JSON contains a value: %q", v)
		}
	}
}

const (
	pemBodyLine    = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj"
	pemTailLine    = "dGhpc0lzTm90QVJlYWxTZWNyZXRCdXRMb29rc0xpa2VPbmU="
	strayBase64Key = "c2VjcmV0VG9rZW5WYWx1ZQ"
)

func TestEnvKeyDiffSkipsMultilineQuotedValues(t *testing.T) {
	previous := []byte("APP=1\n")
	next := []byte("APP=1\nPRIVATE_KEY=\"-----BEGIN PRIVATE KEY-----\n" +
		pemBodyLine + "\n" + pemTailLine + "\nshortline=\nZm9vYmFy=xyz\n-----END PRIVATE KEY-----\"\n" +
		strayBase64Key + "==\nZm9vYmFy==\n" + "AFTER=2\n")
	diff := EnvKeyDiff(previous, next)
	if diff.Hidden != 0 {
		t.Fatalf("hidden = %d; short continuation lines must be skipped, not hidden", diff.Hidden)
	}
	raw, err := json.Marshal(diff)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaked := range []string{pemBodyLine, pemTailLine, strayBase64Key, "BEGIN"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("diff contains a continuation line, %q: %s", leaked, raw)
		}
	}
	want := KeyDiff{Added: []string{"AFTER", "PRIVATE_KEY"}}
	if !reflect.DeepEqual(norm(diff), norm(want)) {
		t.Fatalf("got %+v, want %+v", diff, want)
	}
	// A single-quoted block, and a quoted value that closes on its own line.
	diff = EnvKeyDiff(nil, []byte("A='first\n"+pemBodyLine+"\nlast'\nB=\"one line\"\nC=3\n"))
	if want := (KeyDiff{Added: []string{"A", "B", "C"}}); !reflect.DeepEqual(norm(diff), norm(want)) {
		t.Fatalf("got %+v, want %+v", diff, want)
	}
}

func TestEnvKeyDiffQuoteAfterSpacesStillOpensABlock(t *testing.T) {
	for _, opening := range []string{`A= "first`, `A = 'first`, `export A= "first`} {
		closing := string(opening[strings.IndexAny(opening, `"'`)])
		diff := EnvKeyDiff(nil, []byte(opening+"\nshortline=\nlast"+closing+"\nB=1\n"))
		if want := (KeyDiff{Added: []string{"A", "B"}}); !reflect.DeepEqual(norm(diff), norm(want)) || diff.Hidden != 0 {
			t.Errorf("%q: got %+v, want %+v", opening, diff, want)
		}
	}
}

func TestEnvKeyDiffHidesTokenLikeNames(t *testing.T) {
	encodedName := "dGhpc0lzTm90QVJlYWxTZWNyZXRCdXRMb29rc0xpa2VPbmU"
	next := []byte("OK_NAME=1\n" + encodedName + "=x\n" + strayBase64Key + "=y\n" + strings.Repeat("A", 65) + "=z\n")
	diff := EnvKeyDiff(nil, next)
	raw, _ := json.Marshal(diff)
	for _, leaked := range []string{encodedName, strayBase64Key, strings.Repeat("A", 65)} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("diff shows a name that looks like a value: %s", raw)
		}
	}
	if !reflect.DeepEqual(diff.Added, []string{"OK_NAME"}) || diff.Hidden != 3 {
		t.Fatalf("got added=%v hidden=%d, want [OK_NAME] and 3 hidden", diff.Added, diff.Hidden)
	}
}

func TestEnvKeyDiffKeepsOrdinaryKeys(t *testing.T) {
	next := "KEY=\nexport K=v\nlower.case.name=1\nA_VERY_LONG_BUT_NORMAL_SETTING_NAME_1=2\n"
	diff := EnvKeyDiff(nil, []byte(next))
	want := []string{"A_VERY_LONG_BUT_NORMAL_SETTING_NAME_1", "K", "KEY", "lower.case.name"}
	if !reflect.DeepEqual(diff.Added, want) || diff.Hidden != 0 {
		t.Fatalf("got added=%v hidden=%d, want %v and none hidden", diff.Added, diff.Hidden, want)
	}
}

func TestDisplayKeysOmitsHiddenWhenZeroInJSON(t *testing.T) {
	raw, _ := json.Marshal(KeyDiff{Added: []string{"A"}})
	if strings.Contains(string(raw), "hidden") {
		t.Fatalf("hidden must be omitted when zero: %s", raw)
	}
}
