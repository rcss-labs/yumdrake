package tools

import (
	"context"
	"fmt"
	"sync"
)

// labelLookup caches one turn's label answers: the inventory is read once, each run once.
type labelLookup struct {
	api             APIClient
	mu              sync.Mutex
	inventoryLoaded bool
	environments    map[string]string
	runLabels       map[int64]string
}

// NewLabelLookup returns a per-turn lookup that reads the inventory and runs through api.
func NewLabelLookup(api APIClient) LabelLookup {
	return &labelLookup{api: api, environments: map[string]string{}, runLabels: map[int64]string{}}
}

// LabelOf answers the label of an environment, or UnknownLabel when it is not in the inventory or the read failed.
func (l *labelLookup) LabelOf(ctx context.Context, environment string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.inventoryLoaded {
		if err := l.loadInventory(ctx); err != nil {
			return UnknownLabel, err
		}
		l.inventoryLoaded = true
	}
	if label, ok := l.environments[environment]; ok {
		return label, nil
	}
	return UnknownLabel, nil
}

// LabelOfRun answers the label of a run's environment, or UnknownLabel when the run cannot be read.
func (l *labelLookup) LabelOfRun(ctx context.Context, runID int64) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if label, ok := l.runLabels[runID]; ok {
		return label, nil
	}
	var run struct {
		Label string `json:"label"`
	}
	err := l.api.Get(ctx, fmt.Sprintf("/api/v1/runs/%d", runID), nil, &run)
	if ctx.Err() != nil {
		return UnknownLabel, ctx.Err()
	}
	label := UnknownLabel
	if err == nil && run.Label != "" {
		label = run.Label
	}
	l.runLabels[runID] = label
	return label, nil
}

// loadInventory reads the environments; a failed read leaves the map empty and is not retried this turn.
func (l *labelLookup) loadInventory(ctx context.Context) error {
	var answer struct {
		Environments []struct {
			Name  string `json:"name"`
			Label string `json:"label"`
		} `json:"environments"`
	}
	err := l.api.Get(ctx, "/api/v1/inventory", nil, &answer)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return nil
	}
	for _, environment := range answer.Environments {
		l.environments[environment.Name] = environment.Label
	}
	return nil
}
