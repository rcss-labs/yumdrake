package httprequest

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const tokenValue = "Bearer s3cr3t-token-value"

// echoing answers with the request's headers, as a server that reflects them.
func echoing(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(200)
	for name, values := range r.Header {
		for _, value := range values {
			_, _ = w.Write([]byte(name + ": " + value + "\n"))
		}
	}
}

func secretFixture(t *testing.T, handler http.HandlerFunc) (*fixture, *server) {
	t.Helper()
	s := newServer(t, true, handler)
	f := newFixture(t, s.URL+"/api")
	f.withTLSServer(s)
	f.secret("Authorization", "status_page_token", tokenValue)
	return f, s
}

func TestASecretIsReadOnceAndSentAsTheWholeValueOfItsHeader(t *testing.T) {
	f, s := secretFixture(t, answering(200, "ok"))
	f.plan.Headers = map[string]string{"X-Source": "yumdrake-prod"}
	f.secret("X-Second", "second_token", "second-secret-value")
	out := f.run()
	f.want(out, "succeeded")
	seen := s.last()
	if seen.Header.Get("Authorization") != tokenValue || seen.Header.Get("X-Second") != "second-secret-value" || seen.Header.Get("X-Source") != "yumdrake-prod" {
		t.Errorf("headers = %v", seen.Header)
	}
	for arn, reads := range f.secrets.reads {
		if reads != 1 {
			t.Errorf("%s was read %d times, want once", arn, reads)
		}
	}
	if !strings.Contains(f.log(), "Authorization ← secret status_page_token (masked in this log)") {
		t.Errorf("the log does not name the secret header:\n%s", f.log())
	}
	if all := f.everything(out); strings.Contains(all, "s3cr3t-token-value") || strings.Contains(all, "second-secret-value") {
		t.Errorf("a secret value reached the leg's records:\n%s", all)
	}
	var intent string
	for _, op := range f.env.OpsSnapshot() {
		intent = string(op.Intent)
	}
	if !strings.Contains(intent, `"Authorization"`) || !strings.Contains(intent, `"X-Second"`) {
		t.Errorf("the intent does not list the secret header names: %s", intent)
	}
}

func TestASecretAnAnswerEchoesIsMaskedInTheRecordTheLogAndTheOutputs(t *testing.T) {
	f, _ := secretFixture(t, echoing)
	out := f.run()
	f.want(out, "succeeded")
	if all := f.everything(out); strings.Contains(all, "s3cr3t-token-value") {
		t.Fatalf("the secret reached the leg's records:\n%s", all)
	}
	if !strings.Contains(out.Outputs["result"], "Authorization: ***") {
		t.Errorf("result = %q, want the echoed value masked", out.Outputs["result"])
	}
	if got := f.env.OpsSnapshot()[0].Result; !strings.Contains(string(got), "Authorization: ***") {
		t.Errorf("the recorded answer = %s, want it masked before it is stored", got)
	}
}

func TestAnEchoedSecretIsMaskedInAFailureToo(t *testing.T) {
	f, _ := secretFixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, "bad credentials: "+r.Header.Get("Authorization")) //nolint:gosec // a test server that echoes on purpose, as plain text
	})
	out := f.run()
	f.want(out, "failed")
	if all := f.everything(out); strings.Contains(all, "s3cr3t-token-value") {
		t.Fatalf("the secret reached the leg's records:\n%s", all)
	}
	if !strings.Contains(out.FailureDetail, "***") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
}

func TestOnlyTheTokenOfAnEchoedBearerValueIsMaskedToo(t *testing.T) {
	f, _ := secretFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "token="+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) //nolint:gosec // a test server that echoes on purpose, as plain text
	})
	out := f.run()
	f.want(out, "succeeded")
	if all := f.everything(out); strings.Contains(all, "s3cr3t-token-value") {
		t.Errorf("the token reached the leg's records:\n%s", all)
	}
}

func TestTheSecretsOfTheWholeRunMaskTheAnswerToo(t *testing.T) {
	f, _ := secretFixture(t, answering(200, "another step's value: other-run-secret"))
	f.masker = func(context.Context, []byte) (func(string) string, error) {
		return func(s string) string { return strings.ReplaceAll(s, "other-run-secret", "***") }, nil
	}
	out := f.run()
	f.want(out, "succeeded")
	if all := f.everything(out); strings.Contains(all, "other-run-secret") {
		t.Errorf("another secret of the run was not masked:\n%s", all)
	}
}

func TestWhenTheRunsSecretsCannotBeReadTheAnswerIsNotKept(t *testing.T) {
	f, s := secretFixture(t, answering(200, "an answer nobody could mask"))
	f.masker = func(context.Context, []byte) (func(string) string, error) {
		return nil, context.DeadlineExceeded
	}
	out := f.run()
	f.want(out, "succeeded") // the request is sent and judged by its status
	if s.hits.Load() != 1 {
		t.Errorf("hits = %d", s.hits.Load())
	}
	if all := f.everything(out); strings.Contains(all, "an answer nobody could mask") {
		t.Errorf("an answer that could not be masked was kept or shown:\n%s", all)
	}
	if !strings.Contains(f.log(), "Answer not shown") {
		t.Errorf("the log does not say why there is no answer:\n%s", f.log())
	}
}

func TestASecretWithALineBreakOrControlCharacterIsRefusedAndNothingIsSent(t *testing.T) {
	for name, value := range map[string]string{"LF": "abc\nX-Injected: 1", "CRLF": "abc\r\nX-Injected: 1", "CR": "abcd\refgh", "NUL": "abcd\x00efgh", "DEL": "abcd\x7fefgh"} {
		t.Run(name, func(t *testing.T) {
			f, s := secretFixture(t, answering(200, "ok"))
			f.secrets.values[secretARN("status_page_token")] = value
			out := f.run()
			f.want(out, "failed")
			want := `secret "status_page_token" cannot be sent as a header: its value has a line break or a control character`
			if out.FailureShort != want {
				t.Errorf("short = %q, want %q", out.FailureShort, want)
			}
			if s.hits.Load() != 0 || len(f.env.OpsSnapshot()) != 0 {
				t.Errorf("hits = %d, ops = %d: nothing may be sent or recorded", s.hits.Load(), len(f.env.OpsSnapshot()))
			}
			if strings.Contains(f.everything(out), "X-Injected") {
				t.Error("the value reached the leg's records")
			}
		})
	}
}

// A secret that cannot be sent (too short, unreadable or not text) fails the leg before any request.
func TestASecretThatCannotBeSentFailsTheLegAndSendsNothing(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(f *fixture)
		check   func(t *testing.T, f *fixture, out queue.Outcome)
	}{
		{
			name:    "a secret shorter than four characters",
			prepare: func(f *fixture) { f.secrets.values[secretARN("status_page_token")] = "abc" },
			check: func(t *testing.T, _ *fixture, out queue.Outcome) {
				if out.FailureShort != `secret "status_page_token" is shorter than 4 characters` {
					t.Errorf("short = %q", out.FailureShort)
				}
			},
		},
		{
			name: "a secret that cannot be read",
			prepare: func(f *fixture) {
				f.secrets.errs = map[string]error{secretARN("status_page_token"): &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "User: arn:aws:iam::1:role/x is not authorized"}}
			},
			check: func(t *testing.T, f *fixture, out queue.Outcome) {
				if !strings.Contains(out.FailureShort, `"status_page_token"`) || !strings.Contains(out.FailureShort, "AccessDeniedException") {
					t.Errorf("short = %q", out.FailureShort)
				}
				if strings.Contains(f.everything(out), "is not authorized") {
					t.Errorf("AWS's message was copied:\n%s", f.everything(out))
				}
			},
		},
		{
			name:    "a binary secret",
			prepare: func(f *fixture) { delete(f.secrets.values, secretARN("status_page_token")) },
			check: func(t *testing.T, _ *fixture, out queue.Outcome) {
				if !strings.Contains(out.FailureShort, "not a text secret") {
					t.Errorf("short = %q", out.FailureShort)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, s := secretFixture(t, answering(200, "ok"))
			tc.prepare(f)
			out := f.run()
			f.want(out, "failed")
			if s.hits.Load() != 0 {
				t.Errorf("hits = %d", s.hits.Load())
			}
			tc.check(t, f, out)
		})
	}
}

func TestSecretsAreNeverSentOverPlainHTTP(t *testing.T) {
	s := newServer(t, false, answering(200, "ok"))
	f := newFixture(t, s.URL+"/api")
	f.secret("Authorization", "status_page_token", tokenValue)
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "url must be an https address when the step sends secrets") || s.hits.Load() != 0 {
		t.Errorf("short = %q, hits = %d", out.FailureShort, s.hits.Load())
	}
}

func TestNoSecretIsReadOnceTheRequestWasSentOrTheLegIsCancelled(t *testing.T) {
	f, _ := secretFixture(t, answering(200, "ok"))
	f.want(f.run(), "succeeded")
	for arn := range f.secrets.reads {
		f.secrets.reads[arn] = 0
	}
	f.want(f.run(), "succeeded") // an earlier attempt's record: no secret is needed
	for arn, reads := range f.secrets.reads {
		if reads != 0 {
			t.Errorf("%s was read again for a recorded answer", arn)
		}
	}

	f, _ = secretFixture(t, answering(200, "ok"))
	f.env.Cancel = true
	f.want(f.run(), "cancelled")
	if len(f.secrets.reads) != 0 {
		t.Error("a cancelled leg read its secrets")
	}

	f, s := secretFixture(t, answering(200, "ok"))
	f.env.PresetOps = []store.Op{presetOp("intended", "")}
	f.want(f.run(), "unknown")
	if len(f.secrets.reads) != 0 || s.hits.Load() != 0 {
		t.Error("an ambiguous leg read its secrets or sent")
	}
}

func TestASecretThatCannotBeReadBecauseTheLegStoppedIsUnknownNotFailed(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f, _ := secretFixture(t, answering(200, "ok"))
	f.ctx = ctx
	f.secrets.errs = map[string]error{secretARN("status_page_token"): context.Canceled}
	cancel()
	f.want(f.run(), "unknown")
}
