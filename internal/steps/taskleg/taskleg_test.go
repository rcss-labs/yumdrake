package taskleg

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/approval/approvaltest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
)

type testState struct {
	N     int             `json:"n"`
	Slot  json.RawMessage `json:"slot,omitempty"`
	Other json.RawMessage `json:"other,omitempty"`
}

func TestStateUpdateReturnsACopyAndGetReads(t *testing.T) {
	var st State[testState]
	got := st.Update(func(s *testState) { s.N = 3 })
	if got.N != 3 || st.Get().N != 3 {
		t.Fatalf("update = %+v, get = %+v", got, st.Get())
	}
	if st.Update(nil).N != 3 {
		t.Error("a nil change must only read")
	}
}

func TestStateIsSafeForConcurrentUpdates(t *testing.T) {
	var st State[testState]
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st.Update(func(s *testState) { s.N++ })
		}()
	}
	wg.Wait()
	if st.Get().N != 50 {
		t.Errorf("N = %d, want 50", st.Get().N)
	}
}

func TestPhaseEnvKeepsEachPhaseInItsOwnSlot(t *testing.T) {
	env := &runnertest.Env{Attempt: 1}
	var st State[testState]
	a := PhaseEnv[testState]{Env: env, State: &st, Slot: func(s *testState) *json.RawMessage { return &s.Slot }}
	b := PhaseEnv[testState]{Env: env, State: &st, Slot: func(s *testState) *json.RawMessage { return &s.Other }}

	if found, err := a.Resume(&struct{ X int }{}); found || err != nil {
		t.Fatalf("empty slot resumed: %v %v", found, err)
	}
	if err := a.Checkpoint(context.Background(), map[string]int{"x": 1}); err != nil {
		t.Fatal(err)
	}
	if err := b.Checkpoint(context.Background(), map[string]int{"x": 2}); err != nil {
		t.Fatal(err)
	}
	var got struct{ X int }
	if found, err := a.Resume(&got); !found || err != nil || got.X != 1 {
		t.Errorf("phase a = %+v %v %v", got, found, err)
	}
	if found, err := b.Resume(&got); !found || err != nil || got.X != 2 {
		t.Errorf("phase b = %+v %v %v", got, found, err)
	}
	// The leg's checkpoint holds the whole state, with both slots.
	var saved testState
	if _, err := env.Resume(&saved); err != nil || len(saved.Slot) == 0 || len(saved.Other) == 0 {
		t.Errorf("leg checkpoint = %+v %v", saved, err)
	}
}

func TestPhaseEnvResumeReportsABrokenSlot(t *testing.T) {
	var st State[testState]
	st.Update(func(s *testState) { s.Slot = json.RawMessage(`"not an object"`) })
	e := PhaseEnv[testState]{Env: &runnertest.Env{}, State: &st, Slot: func(s *testState) *json.RawMessage { return &s.Slot }}
	if found, err := e.Resume(&struct{ X int }{}); !found || err == nil {
		t.Errorf("found=%v err=%v, want found with an error", found, err)
	}
}

func TestEnd(t *testing.T) {
	out := End("failed", "short", "detail")
	if out.State != "failed" || out.FailureShort != "short" || out.FailureDetail != "detail" {
		t.Errorf("outcome = %+v", out)
	}
}

func TestSaveFailed(t *testing.T) {
	live := context.Background()
	if out := SaveFailed(live, errors.New("db down")); out.State != "failed" || out.FailureShort != "the leg could not save its progress" {
		t.Errorf("plain error = %+v", out)
	}
	if out := SaveFailed(live, queue.ErrLeaseLost); out.State != "unknown" || out.FailureShort != "the leg ended while saving its progress" {
		t.Errorf("lease lost = %+v", out)
	}
	ended, cancel := context.WithCancel(live)
	cancel()
	if out := SaveFailed(ended, errors.New("x")); out.State != "unknown" {
		t.Errorf("ended context = %+v", out)
	}
}

func TestRealClockSleepsAndStopsWithItsContext(t *testing.T) {
	c := RealClock()
	if c.Now().IsZero() {
		t.Error("Now is zero")
	}
	if err := c.Sleep(context.Background(), time.Millisecond); err != nil {
		t.Errorf("sleep = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("sleep on an ended context = %v", err)
	}
}

type fastClock struct{}

func (fastClock) Now() time.Time { return time.Unix(2_000_000, 0) }
func (fastClock) Sleep(ctx context.Context, _ time.Duration) error {
	select {
	case <-time.After(time.Millisecond):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

var testLeg = approval.Leg{RunID: 5, LegID: 77}

func testRequest() approval.Request {
	return approval.Request{Key: "apply", Title: "Apply it", Summary: "one line"}
}

func deps(w approval.Waiter) ApprovalDeps {
	return ApprovalDeps{Waiter: w, Clock: fastClock{}, PollEvery: time.Millisecond}
}

func TestApproveApproved(t *testing.T) {
	fake := &approvaltest.Fake{}
	env := &runnertest.Env{}
	var seen approval.Pending
	v := Approve(context.Background(), env, deps(fake), testLeg, testRequest(), func(p approval.Pending) *queue.Outcome { seen = p; return nil }, "the apply")
	if !v.Approved || v.Phase != "" || len(v.ApprovedBy) != 1 || v.ApprovedBy[0] != "Approver" {
		t.Fatalf("verdict = %+v", v)
	}
	if seen.Key != "apply" {
		t.Errorf("opened callback got %+v", seen)
	}
	if got := fake.Opened(); len(got) != 1 || got[0].Leg != testLeg {
		t.Errorf("opened = %+v", got)
	}
}

func TestApproveDecisions(t *testing.T) {
	tests := []struct {
		name      string
		decision  approval.Decision
		phase     string
		state     string
		short     string
		detail    string
		wantNoted bool
	}{
		{"rejected", approval.Decision{Outcome: approval.Rejected, By: []approval.Person{{Name: "Sam"}}, Comment: "no"}, "rejected", "failed", "the apply was rejected by Sam", "no", false},
		{"expired", approval.Decision{Outcome: approval.Expired}, "expired", "failed", "the approval expired before anyone decided", "", false},
		{"cancelled", approval.Decision{Outcome: approval.Cancelled, Comment: "withdrawn"}, "cancelled", "cancelled", "the approval was cancelled", "withdrawn", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &approvaltest.Fake{Decide: func(approval.Request) approval.Decision { return tc.decision }}
			v := Approve(context.Background(), &runnertest.Env{}, deps(fake), testLeg, testRequest(), nil, "the apply")
			if v.Approved || v.Phase != tc.phase || v.Outcome.State != tc.state || v.Outcome.FailureShort != tc.short || v.Outcome.FailureDetail != tc.detail {
				t.Errorf("verdict = %+v", v)
			}
		})
	}
}

func TestApproveNounWordsTheRejection(t *testing.T) {
	fake := &approvaltest.Fake{Decide: func(approval.Request) approval.Decision {
		return approval.Decision{Outcome: approval.Rejected, By: []approval.Person{{Name: "Sam"}}}
	}}
	v := Approve(context.Background(), &runnertest.Env{}, deps(fake), testLeg, testRequest(), nil, "the upgrade")
	if v.Outcome.FailureShort != "the upgrade was rejected by Sam" {
		t.Errorf("short = %q", v.Outcome.FailureShort)
	}
}

func TestApproveCancelBeforeOpeningAsksNothing(t *testing.T) {
	fake := &approvaltest.Fake{}
	v := Approve(context.Background(), &runnertest.Env{Cancel: true}, deps(fake), testLeg, testRequest(), nil, "the apply")
	if v.Approved || v.Phase != "cancelled" || v.Outcome.State != "cancelled" || v.Outcome.FailureShort != "cancelled while waiting for the approval" {
		t.Errorf("verdict = %+v", v)
	}
	if len(fake.Opened()) != 0 {
		t.Error("a request was opened after the cancel")
	}
}

func TestApproveCancelWhileWaitingWithdraws(t *testing.T) {
	fake := &approvaltest.Fake{Block: true}
	env := &runnertest.Env{}
	opened := func(approval.Pending) *queue.Outcome {
		env.SetCancel(true)
		return nil
	}
	v := Approve(context.Background(), env, deps(fake), testLeg, testRequest(), opened, "the apply")
	if v.Approved || v.Phase != "cancelled" || v.Outcome.State != "cancelled" ||
		v.Outcome.FailureShort != "cancelled while waiting for the approval" || v.Outcome.FailureDetail != "the approval request was withdrawn" {
		t.Fatalf("verdict = %+v", v)
	}
	if got := fake.Opened(); len(got) != 1 || got[0].Withdrawn != "the leg was cancelled" {
		t.Errorf("opened = %+v", got)
	}
}

func TestApproveOpenFailure(t *testing.T) {
	fake := &approvaltest.Fake{OpenErr: errors.New("db down")}
	v := Approve(context.Background(), &runnertest.Env{}, deps(fake), testLeg, testRequest(), nil, "the apply")
	if v.Approved || v.Phase != "failed" || v.Outcome.State != "failed" || v.Outcome.FailureShort != "the approval could not be opened" || v.Outcome.FailureDetail != "db down" {
		t.Errorf("verdict = %+v", v)
	}
}

func TestApproveOpenWithEndedContextIsUnknown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fake := &approvaltest.Fake{OpenErr: errors.New("x")}
	v := Approve(ctx, &runnertest.Env{}, deps(fake), testLeg, testRequest(), nil, "the apply")
	if v.Phase != "" || v.Outcome.State != "unknown" || v.Outcome.FailureShort != "the leg ended while asking for the approval" {
		t.Errorf("verdict = %+v", v)
	}
}

func TestApproveOpenedCallbackOutcomeEndsIt(t *testing.T) {
	fake := &approvaltest.Fake{}
	stop := SaveFailed(context.Background(), errors.New("x"))
	v := Approve(context.Background(), &runnertest.Env{}, deps(fake), testLeg, testRequest(), func(approval.Pending) *queue.Outcome { return &stop }, "the apply")
	if v.Approved || v.Outcome.FailureShort != stop.FailureShort || v.Outcome.State != stop.State || v.Phase != "" {
		t.Errorf("verdict = %+v", v)
	}
}

type failingWaiter struct {
	approval.Waiter
	err error
}

func (w failingWaiter) Wait(context.Context, approval.Pending) (approval.Decision, error) {
	return approval.Decision{}, w.err
}

func TestApproveWaitFailure(t *testing.T) {
	w := failingWaiter{Waiter: &approvaltest.Fake{}, err: errors.New("database unavailable")}
	v := Approve(context.Background(), &runnertest.Env{}, deps(w), testLeg, testRequest(), nil, "the apply")
	if v.Approved || v.Phase != "failed" || v.Outcome.State != "failed" || v.Outcome.FailureShort != "the approval wait failed" || v.Outcome.FailureDetail != "database unavailable" {
		t.Errorf("verdict = %+v", v)
	}
}

func TestApproveContextEndedWhileWaitingIsUnknown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	fake := &approvaltest.Fake{Block: true}
	v := Approve(ctx, &runnertest.Env{}, deps(fake), testLeg, testRequest(), func(approval.Pending) *queue.Outcome { cancel(); return nil }, "the apply")
	if v.Approved || v.Phase != "" || v.Outcome.State != "unknown" || v.Outcome.FailureShort != "the leg ended while waiting for the approval" {
		t.Errorf("verdict = %+v", v)
	}
}
