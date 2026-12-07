//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestRunAndPlanServeRequiresMet(t *testing.T) {
	f := newRunFixture(t)
	satisfier := f.newRun(f.otherJobID, devEnvironment, "s1")
	met := []store.RequiresMet{{
		Entry: 0, Job: "deploy-backends", Service: "s1", Version: "1.4.2", RunID: satisfier,
		Environment: devEnvironment, FinishedAt: time.Date(2026, 12, 6, 9, 30, 0, 0, time.UTC),
	}}
	encoded, err := json.Marshal(met)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	withMet := f.newRun(f.jobID, devEnvironment, "s1")
	if err := store.SetRunRequiresMet(context.Background(), f.pool, withMet, encoded); err != nil {
		t.Fatalf("SetRunRequiresMet: %v", err)
	}
	f.storePlan(withMet, manifest.Manifest{RunID: withMet, Environment: devEnvironment, Label: "dev", AWSAccount: "111122223333"})
	plain := f.newRun(f.jobID, devEnvironment, "s2")
	f.storePlan(plain, manifest.Manifest{RunID: plain, Environment: devEnvironment, Label: "dev", AWSAccount: "111122223333"})

	wantMet := func(t *testing.T, raw map[string]any, want []store.RequiresMet) {
		t.Helper()
		got, ok := raw["requires_met"]
		if !ok {
			t.Fatalf("response has no requires_met: %v", raw)
		}
		list, ok := got.([]any)
		if !ok {
			t.Fatalf("requires_met = %#v, want a list", got)
		}
		var decoded []store.RequiresMet
		again, _ := json.Marshal(list)
		if err := json.Unmarshal(again, &decoded); err != nil {
			t.Fatalf("decode requires_met: %v", err)
		}
		if !reflect.DeepEqual(decoded, want) {
			t.Errorf("requires_met = %+v, want %+v", decoded, want)
		}
	}
	wantEmpty := func(t *testing.T, raw map[string]any) {
		t.Helper()
		if list, ok := raw["requires_met"].([]any); !ok || len(list) != 0 {
			t.Errorf("requires_met = %#v, want an empty list", raw["requires_met"])
		}
	}

	code, run := f.get(f.adminToken, runPath(withMet, ""))
	if code != http.StatusOK {
		t.Fatalf("GET run = %d", code)
	}
	wantMet(t, run, met)

	code, plan := f.get(f.adminToken, runPath(withMet, "/plan"))
	if code != http.StatusOK {
		t.Fatalf("GET plan = %d", code)
	}
	wantMet(t, plan, met)

	code, run = f.get(f.adminToken, runPath(plain, ""))
	if code != http.StatusOK {
		t.Fatalf("GET plain run = %d", code)
	}
	wantEmpty(t, run)

	code, plan = f.get(f.adminToken, runPath(plain, "/plan"))
	if code != http.StatusOK {
		t.Fatalf("GET plain plan = %d", code)
	}
	wantEmpty(t, plan)
}
