package tools

import (
	"context"
	"net/http"
	"testing"
)

func TestLabelOfReadsInventoryOnce(t *testing.T) {
	api := &diffFakeAPI{bodies: map[string][]byte{"/api/v1/inventory": diffFixture(t, "label_inventory.json")}}
	lookup := NewLabelLookup(api)
	for i := 0; i < 3; i++ {
		label, err := lookup.LabelOf(context.Background(), "prod-eu")
		if err != nil || label != "prod" {
			t.Fatalf("LabelOf(prod-eu) = %q, %v; want prod, nil", label, err)
		}
	}
	if len(api.requests) != 1 {
		t.Errorf("inventory requests = %v, want exactly one", api.requests)
	}
}

func TestLabelOfUnknown(t *testing.T) {
	api := &diffFakeAPI{bodies: map[string][]byte{"/api/v1/inventory": diffFixture(t, "label_inventory.json")}}
	label, err := NewLabelLookup(api).LabelOf(context.Background(), "nowhere")
	if err != nil || label != UnknownLabel {
		t.Errorf("LabelOf(nowhere) = %q, %v; want UnknownLabel, nil", label, err)
	}
}

func TestLabelOfRunCaches(t *testing.T) {
	api := &diffFakeAPI{bodies: map[string][]byte{"/api/v1/runs/4801": diffFixture(t, "diff_run_a.json")}}
	lookup := NewLabelLookup(api)
	for i := 0; i < 2; i++ {
		label, err := lookup.LabelOfRun(context.Background(), 4801)
		if err != nil || label != "production" {
			t.Fatalf("LabelOfRun(4801) = %q, %v; want production, nil", label, err)
		}
	}
	if len(api.requests) != 1 {
		t.Errorf("run requests = %v, want exactly one", api.requests)
	}
}

func TestLabelLookupOnFailure(t *testing.T) {
	cases := []struct {
		name string
		err  *APIError
	}{
		{"server error", &APIError{Status: http.StatusInternalServerError, Code: "boom", Message: "down"}},
		{"forbidden", &APIError{Status: http.StatusForbidden, Code: "forbidden", Message: "needs view_runs"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			api := &diffFakeAPI{errs: map[string]error{
				"/api/v1/inventory": c.err,
				"/api/v1/runs/4801": c.err,
			}}
			lookup := NewLabelLookup(api)
			if label, err := lookup.LabelOf(context.Background(), "prod-eu"); err != nil || label != UnknownLabel {
				t.Errorf("LabelOf = %q, %v; want UnknownLabel, nil", label, err)
			}
			if label, err := lookup.LabelOfRun(context.Background(), 4801); err != nil || label != UnknownLabel {
				t.Errorf("LabelOfRun = %q, %v; want UnknownLabel, nil", label, err)
			}
		})
	}
}
