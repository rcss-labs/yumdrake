package outputs

import (
	"reflect"
	"strings"
	"testing"
)

func TestSettleKeepsExactlyTheOutputsOfTheAction(t *testing.T) {
	got, lines := Settle("lambda-deploy", map[string]string{"version": "7", "code_sha256": "abc=", "invented": "x"}, nil)
	want := map[string]string{"version": "7", "code_sha256": "abc="}
	if !reflect.DeepEqual(got, want) || len(lines) != 0 {
		t.Fatalf("got %v %v, want %v", got, lines, want)
	}
	// What the action did not find is stored empty, so a reader never fails on a leg that did its work.
	got, _ = Settle("lambda-deploy", map[string]string{"version": "7"}, nil)
	if !reflect.DeepEqual(got, map[string]string{"version": "7", "code_sha256": ""}) {
		t.Errorf("got %v", got)
	}
	if got, _ := Settle("verify", map[string]string{"x": "y"}, nil); len(got) != 0 {
		t.Errorf("an action without outputs stores none, got %v", got)
	}
}

func TestSettleCleansAndCutsAValue(t *testing.T) {
	long := strings.Repeat("é", 1500)
	got, lines := Settle("lambda-invoke", map[string]string{
		"status": "200",
		"result": "{\"a\":\n\t\"b\"}\u202e\x00" + long,
	}, nil)
	result := got["result"]
	if strings.ContainsAny(result, "\n\t\x00\u202e") {
		t.Errorf("control or format characters are left in %q", head(result))
	}
	if !strings.HasPrefix(result, `{"a":"b"}é`) {
		t.Errorf("result starts %q", head(result))
	}
	if n := len([]rune(result)); n != 1024 {
		t.Errorf("result is %d characters, want 1024", n)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], `"result"`) || !strings.Contains(lines[0], "1024") || strings.Contains(lines[0], "é") {
		t.Errorf("lines = %q: the cut is logged by name", lines)
	}
	if got["status"] != "200" {
		t.Errorf("status = %q", got["status"])
	}
	if bad, _ := Settle("lambda-invoke", map[string]string{"result": "a\xffb"}, nil); bad["result"] != "ab" {
		t.Errorf("invalid UTF-8 is dropped, got %q", bad["result"])
	}
}

func TestSettleEmptiesAValueThatHoldsASecretWithoutNamingIt(t *testing.T) {
	const secret = "s3cr3t-value"
	holds := func(text string) bool { return strings.Contains(text, secret) }
	for name, value := range map[string]string{
		"equal":  secret,
		"inside": `{"password": "` + secret + `"}`,
		"made whole by removing a control character": "s3cr3t\n-value",
		"past a cut": strings.Repeat("a", 1020) + secret, // the cut would leave part of it
	} {
		t.Run(name, func(t *testing.T) {
			got, lines := Settle("lambda-invoke", map[string]string{"status": "200", "result": value}, holds)
			if got["result"] != "" || got["status"] != "200" {
				t.Fatalf("got %v", got)
			}
			if len(lines) != 1 || !strings.Contains(lines[0], `"result"`) || strings.Contains(lines[0], secret) {
				t.Errorf("lines = %q", lines)
			}
		})
	}
}

func TestSettleEmptiesAValueThatHoldsASignedLink(t *testing.T) {
	for _, value := range []string{
		"https://bucket.s3.amazonaws.com/key?X-Amz-Signature=abcdef&X-Amz-Expires=60",
		"see x-amz-credential=AKIA%2Fx",
	} {
		got, lines := Settle("lambda-invoke", map[string]string{"result": value}, nil)
		if got["result"] != "" || len(lines) != 1 || !strings.Contains(lines[0], "signed link") || strings.Contains(lines[0], "Signature") {
			t.Errorf("%q: got %v %q", value, got, lines)
		}
	}
	got, _ := Settle("lambda-invoke", map[string]string{"result": "https://example.com/a?b=c"}, nil)
	if got["result"] != "https://example.com/a?b=c" {
		t.Errorf("an ordinary address is fine, got %q", got["result"])
	}
}

func head(text string) string {
	if runes := []rune(text); len(runes) > 30 {
		return string(runes[:30])
	}
	return text
}
