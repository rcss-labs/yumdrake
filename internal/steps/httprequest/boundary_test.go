package httprequest

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// An operation recorded by an earlier attempt, as the store keeps it.
func presetOp(state string, result string) store.Op {
	return store.Op{ID: 1, LegID: legID, Seq: 1, Name: OpSend, Key: "send:902", State: state, Result: []byte(result)}
}

func opState(f *fixture) string {
	ops := f.env.OpsSnapshot()
	if len(ops) != 1 {
		f.t.Fatalf("ops = %+v, want one", ops)
	}
	return ops[0].State
}

// reset reads the request and drops the connection without answering.
func reset(w http.ResponseWriter, _ *http.Request) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func TestARequestNeverWrittenFailsTheLegAndIsRecordedFailed(t *testing.T) {
	t.Run("connection refused", func(t *testing.T) {
		s := newServer(t, false, answering(200, ""))
		target := s.URL
		s.Close()
		f := newFixture(t, target+"/api?token=query-token")
		out := f.run()
		f.want(out, "failed")
		if out.FailureShort != "could not reach "+target+"/api" {
			t.Errorf("short = %q", out.FailureShort)
		}
		if opState(f) != "failed" {
			t.Errorf("the operation is %q, want failed", opState(f))
		}
		if all := f.everything(out); strings.Contains(all, "query-token") || strings.Contains(all, "connect:") || strings.Contains(all, "dial tcp") {
			t.Errorf("Go's error text or the query reached the leg:\n%s", all)
		}
	})
	t.Run("no such host", func(t *testing.T) {
		f := newFixture(t, "http://nosuch.test:8080/api")
		f.network.Lookup = func(context.Context, string) ([]netip.Addr, error) {
			return nil, &net.DNSError{Err: "no such host", Name: "nosuch.test", IsNotFound: true}
		}
		out := f.run()
		f.want(out, "failed")
		if out.FailureShort != "could not reach http://nosuch.test:8080/api: no such host" {
			t.Errorf("short = %q", out.FailureShort)
		}
	})
	t.Run("TLS failure", func(t *testing.T) {
		s := newServer(t, false, answering(200, ""))
		f := newFixture(t, strings.Replace(s.URL, "http://", "https://", 1)+"/api")
		out := f.run()
		f.want(out, "failed")
		if !strings.HasSuffix(out.FailureShort, ": TLS error") || s.hits.Load() != 0 {
			t.Errorf("short = %q, hits = %d", out.FailureShort, s.hits.Load())
		}
	})
}

func TestARequestWrittenWithoutACompleteAnswerEndsUnknownAndIsNeverRepeated(t *testing.T) {
	handlers := map[string]func(release chan struct{}) http.HandlerFunc{
		"the server hangs past the timeout": func(release chan struct{}) http.HandlerFunc {
			return func(http.ResponseWriter, *http.Request) { <-release }
		},
		"the connection is reset": func(chan struct{}) http.HandlerFunc { return reset },
		"the body stops half way": func(release chan struct{}) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(200)
				_, _ = w.Write([]byte("partial"))
				w.(http.Flusher).Flush()
				<-release
			}
		},
	}
	for name, handler := range handlers {
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			s := newServer(t, false, handler(release))
			t.Cleanup(func() { close(release) }) // runs before the server's Close, which waits for handlers
			f := newFixture(t, s.URL+"/api?token=query-token")
			f.plan.Body = `{"a":1}`
			f.timeout = 200 * time.Millisecond
			out := f.run()
			f.want(out, "unknown")
			if want := "no answer from " + s.URL + "/api: the request may have been received, so it was not sent again"; out.FailureShort != want {
				t.Errorf("short = %q, want %q", out.FailureShort, want)
			}
			if s.hits.Load() != 1 {
				t.Errorf("the server saw %d requests, want exactly 1 (no replay)", s.hits.Load())
			}
			if opState(f) != "intended" {
				t.Errorf("the operation is %q, want it left intended so the next attempt cannot send", opState(f))
			}
			if all := f.everything(out); strings.Contains(all, "query-token") || strings.Contains(all, "EOF") {
				t.Errorf("Go's error text or the query reached the leg:\n%s", all)
			}
		})
	}
}

func TestALeaseLostWhileTheRequestIsInFlightEndsUnknown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	release := make(chan struct{})
	s := newServer(t, false, func(http.ResponseWriter, *http.Request) { cancel(); <-release })
	t.Cleanup(func() { close(release) })
	f := newFixture(t, s.URL)
	f.ctx = ctx
	f.want(f.run(), "unknown")
	if s.hits.Load() != 1 || opState(f) != "intended" {
		t.Errorf("hits = %d, operation %q", s.hits.Load(), opState(f))
	}
}

func TestAnAnswerAnEarlierAttemptRecordedIsJudgedAgainAndNeverSentAgain(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		status      int
		body        string
	}{{"succeeded", "succeeded", 200, "ok"}, {"failed", "failed", 503, "later"}} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t, false, answering(tc.status, tc.body))
			f := newFixture(t, s.URL+"/api")
			first := f.run()
			f.want(first, tc.state)
			second := f.run()
			f.want(second, tc.state)
			if s.hits.Load() != 1 {
				t.Fatalf("the server saw %d requests, want 1: the second attempt must use the record", s.hits.Load())
			}
			if second.FailureShort != first.FailureShort || second.Outputs["status"] != first.Outputs["status"] {
				t.Errorf("first %+v, second %+v", first, second)
			}
			if !strings.Contains(f.log(), "Using the answer an earlier attempt recorded; the request is not sent again.") {
				t.Errorf("the log does not say the record was used:\n%s", f.log())
			}
		})
	}
}

func TestARecordedAnswerIsJudgedAgainstThePlanAsItIsNow(t *testing.T) {
	s := newServer(t, false, answering(200, `{"ok":true}`))
	f := newFixture(t, s.URL)
	f.want(f.run(), "succeeded")
	f.plan.ExpectStatus = 201 // the plan an approver reads now says 201
	out := f.run()
	f.want(out, "failed")
	if s.hits.Load() != 1 {
		t.Errorf("hits = %d", s.hits.Load())
	}
}

func TestARequestAnEarlierAttemptSentWithoutARecordedAnswerStaysUnknown(t *testing.T) {
	s := newServer(t, false, answering(200, ""))
	f := newFixture(t, s.URL)
	f.env.PresetOps = []store.Op{presetOp("intended", "")}
	out := f.run()
	f.want(out, "unknown")
	want := "an earlier attempt sent the request and its answer was not recorded: it may have been received, so it was not sent again"
	if out.FailureShort != want || s.hits.Load() != 0 {
		t.Errorf("short = %q, hits = %d", out.FailureShort, s.hits.Load())
	}
}

func TestARequestAnEarlierAttemptCouldNotSendIsNotTriedAgain(t *testing.T) {
	s := newServer(t, false, answering(200, ""))
	f := newFixture(t, s.URL)
	f.env.PresetOps = []store.Op{presetOp("failed", `{"error":"could not reach"}`)}
	out := f.run()
	f.want(out, "failed")
	if s.hits.Load() != 0 || !strings.Contains(out.FailureShort, "earlier attempt") {
		t.Errorf("short = %q, hits = %d", out.FailureShort, s.hits.Load())
	}
}

func TestACancelAfterTheRequestWasIntendedDoesNotHideTheEarlierRecord(t *testing.T) {
	s := newServer(t, false, answering(200, "ok"))
	f := newFixture(t, s.URL)
	f.want(f.run(), "succeeded")
	f.env.SetCancel(true)
	f.want(f.run(), "succeeded") // the request went out; cancelling now changes nothing
	if s.hits.Load() != 1 {
		t.Errorf("hits = %d", s.hits.Load())
	}
}
