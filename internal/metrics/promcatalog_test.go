package metrics

import (
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/config"
)

func TestPromCatalogCoversEveryEMFMetric(t *testing.T) {
	for _, name := range config.MetricNames {
		rows := 0
		for _, def := range PromCatalog {
			for _, emf := range def.EMF {
				if emf == name {
					rows++
				}
			}
		}
		if rows != 1 {
			t.Errorf("EMF metric %s is in %d catalogue rows, want exactly 1", name, rows)
		}
	}
}

func TestPromCatalogNamesAreValid(t *testing.T) {
	if len(PromCatalog) != 20 {
		t.Fatalf("catalogue has %d rows, want 20", len(PromCatalog))
	}
	seen := map[string]bool{}
	for _, def := range PromCatalog {
		if seen[def.Name] {
			t.Errorf("name %s appears twice", def.Name)
		}
		seen[def.Name] = true
		if !strings.HasPrefix(def.Name, "yumdrake_") {
			t.Errorf("name %s does not start with yumdrake_", def.Name)
		}
		isCounter := strings.HasSuffix(def.Name, "_total")
		if (def.Kind == PromCounter) != isCounter {
			t.Errorf("name %s has kind %s; only counters end in _total", def.Name, def.Kind)
		}
		if strings.TrimSpace(def.Help) == "" {
			t.Errorf("name %s has no help text", def.Name)
		}
	}
}
