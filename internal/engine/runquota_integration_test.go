//go:build integration

package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/manifest"
)

func (h *harness) tryCreate(p auth.Principal) error {
	_, err := h.eng.Create(context.Background(), p, h.sourceID, testEnvironment, selection("s1"), "web", false)
	return err
}

func TestCreateRefusesRunsPastThePersonsOpenRunCap(t *testing.T) {
	h := newHarness(t, harnessOptions{quotas: RunQuotas{PerUser: 3, PerEnvironment: 100}})
	var first int64
	for i := 0; i < 3; i++ {
		run := h.create(h.starter, false, "s1")
		if i == 0 {
			first = run.ID
		}
	}
	err := h.tryCreate(h.starter)
	var tooMany *TooManyRunsError
	if !errors.As(err, &tooMany) || !errors.Is(err, ErrTooManyRuns) {
		t.Fatalf("fourth Create = %v, want TooManyRunsError", err)
	}
	if tooMany.Open != 3 || tooMany.Limit != 3 || tooMany.Environment != "" {
		t.Errorf("error = %+v, want 3 open of 3 for the person", tooMany)
	}
	if !strings.Contains(err.Error(), "3 runs") || !strings.Contains(err.Error(), "cancel") {
		t.Errorf("message %q does not say how many are open and how to free a slot", err)
	}

	// Another person is still served.
	if err := h.tryCreate(h.starterApprover); err != nil {
		t.Fatalf("another person's Create = %v", err)
	}

	// Cancelling one run frees a slot.
	if err := h.eng.Cancel(context.Background(), h.starter, first); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	h.expectState(first, "cancelled")
	if err := h.tryCreate(h.starter); err != nil {
		t.Fatalf("Create after a cancel = %v", err)
	}
}

func TestCreateRefusesRunsPastTheEnvironmentsOpenRunCap(t *testing.T) {
	h := newHarness(t, harnessOptions{quotas: RunQuotas{PerUser: 10, PerEnvironment: 4}})
	for i := 0; i < 2; i++ {
		h.create(h.starter, false, "s1")
		h.create(h.starterApprover, false, "s1")
	}
	err := h.tryCreate(h.starter)
	var tooMany *TooManyRunsError
	if !errors.As(err, &tooMany) {
		t.Fatalf("Create past the environment cap = %v, want TooManyRunsError", err)
	}
	if tooMany.Environment != testEnvironment || tooMany.Open != 4 || tooMany.Limit != 4 {
		t.Errorf("error = %+v, want 4 open of 4 in %s", tooMany, testEnvironment)
	}
}

func TestOpenRunCapDoesNotCountRunsThatStartedExecuting(t *testing.T) {
	h := newHarness(t, harnessOptions{quotas: RunQuotas{PerUser: 1, PerEnvironment: 100}})
	run := h.running("s1")
	h.expectState(run.ID, "running")
	if err := h.tryCreate(h.starter); err != nil {
		t.Fatalf("Create while only a running run exists = %v", err)
	}
}

func TestConcurrentCreatesCannotPassThePersonsCap(t *testing.T) {
	h := newHarness(t, harnessOptions{quotas: RunQuotas{PerUser: 3, PerEnvironment: 100}})
	results := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() { results <- h.tryCreate(h.starter) }()
	}
	created := 0
	for i := 0; i < 8; i++ {
		if err := <-results; err == nil {
			created++
		} else if !errors.Is(err, ErrTooManyRuns) {
			t.Fatalf("Create = %v", err)
		}
	}
	if created != 3 {
		t.Errorf("%d concurrent creates succeeded, want exactly 3", created)
	}
}

// A restore queues a resolve leg like any run, so it is refused past the
// person's cap too.
func TestCreateRestoreRefusesRunsPastThePersonsOpenRunCap(t *testing.T) {
	h := newHarness(t, harnessOptions{quotas: RunQuotas{PerUser: 1, PerEnvironment: 100}})
	source := h.finishedRun("succeeded", []manifest.Service{restoreService("s1")}, map[string]string{"s1": "update-service"})
	h.create(h.starter, false, "s1")

	_, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "web", false)
	var tooMany *TooManyRunsError
	if !errors.As(err, &tooMany) || !errors.Is(err, ErrTooManyRuns) {
		t.Fatalf("CreateRestore past the cap = %v, want TooManyRunsError", err)
	}
	if tooMany.Open != 1 || tooMany.Limit != 1 {
		t.Errorf("error = %+v, want 1 open of 1 for the person", tooMany)
	}
}
