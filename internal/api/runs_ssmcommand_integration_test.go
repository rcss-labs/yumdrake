//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

const ssmCommandResultJSON = `{"command_id":"c-1","instances":[{"id":"i-0abc","status":"Success","exit_code":0}]}`

func TestRunLegShowsSSMCommandResultOnlyForSSMCommandSteps(t *testing.T) {
	f := newRunFixture(t)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	// Both steps carry the same result; only the ssm-command step may expose it.
	f.exec(`UPDATE run_steps SET use = 'ssm-command' WHERE run_id = $1 AND name = 'config'`, id)
	f.exec(`UPDATE run_steps SET use = 'ec2-action' WHERE run_id = $1 AND name = 'deploy'`, id)
	f.exec(`UPDATE legs SET state = 'succeeded', result = '`+ssmCommandResultJSON+`'
	        WHERE run_id = $1 AND step_id IN (SELECT id FROM run_steps WHERE run_id = $1 AND name IN ('config', 'deploy'))`, id)

	var want any
	if err := json.Unmarshal([]byte(ssmCommandResultJSON), &want); err != nil {
		t.Fatalf("fixture JSON: %v", err)
	}
	got := f.mustDo("GET", runPath(id, ""), nil, http.StatusOK)
	found := false
	for _, raw := range got["legs"].([]any) {
		leg := raw.(map[string]any)
		if leg["step"] != "config" {
			if _, has := leg["ssm_command"]; has {
				t.Errorf("leg %v (%v) exposes ssm_command %v, want none", leg["step"], leg["kind"], leg["ssm_command"])
			}
			continue
		}
		found = true
		if !reflect.DeepEqual(leg["ssm_command"], want) {
			t.Errorf("config leg ssm_command = %v, want %v", leg["ssm_command"], want)
		}
	}
	if !found {
		t.Fatal("no config leg in the run")
	}
}
