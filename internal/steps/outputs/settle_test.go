package outputs

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// secretsOf is the lazy check Settle takes, and counts how often it is asked.
type secretsOf struct {
	holds func(string) bool
	err   error
	asked int
}

func (c *secretsOf) get() (func(string) bool, error) {
	c.asked++
	return c.holds, c.err
}

func lazy(holds func(string) bool) func() (func(string) bool, error) {
	return (&secretsOf{holds: holds}).get
}

func TestSettleKeepsExactlyTheOutputsOfTheAction(t *testing.T) {
	got, lines := Settle("lambda-deploy", "", map[string]string{"version": "7", "code_sha256": "abc=", "invented": "x"}, nil)
	want := map[string]string{"version": "7", "code_sha256": "abc="}
	if !reflect.DeepEqual(got, want) || len(lines) != 0 {
		t.Fatalf("got %v %v, want %v", got, lines, want)
	}
	// What the action did not find is not stored, so a reader never fails on a leg that did its work.
	got, _ = Settle("lambda-deploy", "", map[string]string{"version": "7"}, nil)
	if !reflect.DeepEqual(got, map[string]string{"version": "7", "code_sha256": ""}) {
		t.Errorf("got %v", got)
	}
	// A single-function lambda-deploy gives no versions: its stored outputs stay what they were.
	got, _ = Settle("lambda-deploy", "", map[string]string{"version": "7", "code_sha256": "abc="}, nil)
	if !reflect.DeepEqual(got, map[string]string{"version": "7", "code_sha256": "abc="}) {
		t.Errorf("single-function deploy: got %v", got)
	}
	got, _ = Settle("lambda-deploy", "", map[string]string{"code_sha256": "abc=", "versions": `{"a":"3"}`}, nil)
	if !reflect.DeepEqual(got, map[string]string{"code_sha256": "abc=", "versions": `{"a":"3"}`}) {
		t.Errorf("several-function deploy: got %v", got)
	}
	if got, _ := Settle("verify", "", map[string]string{"x": "y"}, nil); len(got) != 0 {
		t.Errorf("an action without outputs stores none, got %v", got)
	}
}

// An output a leg did not give is not stored, so a step that reads it fails
// when its leg starts (see TestAReaderOfAnOutputALegDidNotGiveFails).
func TestSettleStoresOnlyTheOutputsAFunctionStepGave(t *testing.T) {
	cases := []struct {
		name, use string
		given     map[string]string
		want      map[string]string
	}{
		{"single-function alias", "lambda-alias", map[string]string{"version": "9", "previous": "7"}, map[string]string{"version": "9", "previous": "7"}},
		{"several-function alias", "lambda-alias", map[string]string{"versions": `{"a":"9"}`}, map[string]string{"versions": `{"a":"9"}`}},
		{"single-function shift", "lambda-shift", map[string]string{"version": "9", "previous": "7"}, map[string]string{"version": "9", "previous": "7"}},
		{"several-function shift", "lambda-shift", map[string]string{"versions": `{"a":"9"}`}, map[string]string{"versions": `{"a":"9"}`}},
		{"check that measured only invocations", "lambda-check", map[string]string{"invocations": "5", "errors": "0", "throttles": "0"}, map[string]string{"invocations": "5", "errors": "0", "throttles": "0"}},
		{"check that measured the error rate", "lambda-check", map[string]string{"invocations": "5", "errors": "1", "throttles": "0", "error_rate": "20"}, map[string]string{"invocations": "5", "errors": "1", "throttles": "0", "error_rate": "20"}},
		{"several-function deploy gives no version", "lambda-deploy", map[string]string{"versions": `{"a":"3"}`, "code_sha256": "x"}, map[string]string{"versions": `{"a":"3"}`, "code_sha256": "x"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := Settle(tc.use, "", tc.given, nil); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSettleCleansAndCutsAValue(t *testing.T) {
	long := strings.Repeat("é", 1500)
	got, lines := Settle("lambda-invoke", "", map[string]string{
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
	if bad, _ := Settle("lambda-invoke", "", map[string]string{"result": "a\xffb"}, nil); bad["result"] != "ab" {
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
			got, lines := Settle("lambda-invoke", "", map[string]string{"status": "200", "result": value}, lazy(holds))
			if _, kept := got["result"]; kept || got["status"] != "200" {
				t.Fatalf("got %v: the refused value must have no key", got)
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
		got, lines := Settle("lambda-invoke", "", map[string]string{"result": value}, nil)
		if _, kept := got["result"]; kept || len(lines) != 1 || !strings.Contains(lines[0], "signed link") || strings.Contains(lines[0], "Signature") {
			t.Errorf("%q: got %v %q", value, got, lines)
		}
	}
	got, _ := Settle("lambda-invoke", "", map[string]string{"result": "https://example.com/a?b=c"}, nil)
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

func TestSettleLooksAtOnlyTheValuesFromOutside(t *testing.T) {
	// A short secret such as "prod" is in the task definition's name: a value
	// Yumdrake knows is never compared and never blanked.
	check := &secretsOf{holds: func(text string) bool { return strings.Contains(text, "prod") }}
	got, lines := Settle("ecs-deploy", "", map[string]string{"task_definition": "myapp-prod:12", "image_digest": "sha256:abc"}, check.get)
	if got["task_definition"] != "myapp-prod:12" || got["image_digest"] != "sha256:abc" || len(lines) != 0 {
		t.Errorf("got %v %v", got, lines)
	}
	if check.asked != 0 {
		t.Errorf("the secrets were asked for %d times for values Yumdrake knows", check.asked)
	}
	// An empty value from outside needs no check either; a value is asked once.
	check = &secretsOf{holds: func(string) bool { return false }}
	got, _ = Settle("lambda-invoke", "", map[string]string{"status": "200", "result": ""}, check.get)
	if v, ok := got["result"]; !ok || v != "" || check.asked != 0 {
		t.Errorf("an empty answer is stored empty without a check: %v asked %d", got, check.asked)
	}
	got, _ = Settle("lambda-invoke", "", map[string]string{"status": "200", "result": "fine"}, check.get)
	if got["result"] != "fine" || check.asked != 1 {
		t.Errorf("got %v asked %d", got, check.asked)
	}
}

func TestSettleKeepsKnownValuesWhenTheCheckCannotBeMade(t *testing.T) {
	check := &secretsOf{err: errors.New(`secret "db" could not be read (ThrottlingException)`)}
	got, lines := Settle("lambda-invoke", "", map[string]string{"status": "200", "result": "answer"}, check.get)
	if _, kept := got["result"]; kept || got["status"] != "200" {
		t.Fatalf("got %v", got)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], `"result"`) || !strings.Contains(lines[0], "could not be checked") || strings.Contains(lines[0], "answer") {
		t.Errorf("lines = %q", lines)
	}
}
