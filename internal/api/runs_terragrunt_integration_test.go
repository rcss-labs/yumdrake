//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

const terragruntViewJSON = `{"phase":"awaiting_approval","summary":{"units":[],"add":1,"change":0,"destroy":0},"commit":"abc123"}`

func TestRunLegShowsTerragruntViewOnlyForTerragruntSteps(t *testing.T) {
	f := newRunFixture(t)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	// Both steps carry the same result; only the terragrunt-plan step may expose the view.
	f.exec(`UPDATE run_steps SET use = 'terragrunt-plan' WHERE run_id = $1 AND name = 'config'`, id)
	f.exec(`UPDATE run_steps SET use = 'ec2-action' WHERE run_id = $1 AND name = 'deploy'`, id)
	f.exec(`UPDATE legs SET state = 'succeeded', result = '{"terragrunt":`+terragruntViewJSON+`,"rollout":{"status":"x"}}'
	        WHERE run_id = $1 AND step_id IN (SELECT id FROM run_steps WHERE run_id = $1 AND name IN ('config', 'deploy'))`, id)

	var want any
	if err := json.Unmarshal([]byte(terragruntViewJSON), &want); err != nil {
		t.Fatalf("fixture JSON: %v", err)
	}
	got := f.mustDo("GET", runPath(id, ""), nil, http.StatusOK)
	found := false
	for _, raw := range got["legs"].([]any) {
		leg := raw.(map[string]any)
		if leg["step"] != "config" {
			if _, has := leg["terragrunt"]; has {
				t.Errorf("leg %v (%v) exposes terragrunt %v, want none", leg["step"], leg["kind"], leg["terragrunt"])
			}
			continue
		}
		found = true
		if !reflect.DeepEqual(leg["terragrunt"], want) {
			t.Errorf("config leg terragrunt = %v, want %v", leg["terragrunt"], want)
		}
	}
	if !found {
		t.Fatal("no config leg in the run")
	}
}
