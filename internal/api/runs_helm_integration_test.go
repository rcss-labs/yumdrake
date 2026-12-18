//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

const helmViewJSON = `{"phase":"awaiting_approval","summary":{"add":1,"change":2,"remove":0},"revision":4}`

func TestRunLegShowsHelmViewOnlyForHelmSteps(t *testing.T) {
	f := newRunFixture(t)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	// Both steps carry the same result; only the helm-upgrade step may expose the view.
	f.exec(`UPDATE run_steps SET use = 'helm-upgrade' WHERE run_id = $1 AND name = 'config'`, id)
	f.exec(`UPDATE run_steps SET use = 'ec2-action' WHERE run_id = $1 AND name = 'deploy'`, id)
	f.exec(`UPDATE legs SET state = 'succeeded', result = '{"helm":`+helmViewJSON+`,"values":"secret: x"}'
	        WHERE run_id = $1 AND step_id IN (SELECT id FROM run_steps WHERE run_id = $1 AND name IN ('config', 'deploy'))`, id)

	var want any
	if err := json.Unmarshal([]byte(helmViewJSON), &want); err != nil {
		t.Fatalf("fixture JSON: %v", err)
	}
	got := f.mustDo("GET", runPath(id, ""), nil, http.StatusOK)
	found := false
	for _, raw := range got["legs"].([]any) {
		leg := raw.(map[string]any)
		if leg["step"] != "config" {
			if _, has := leg["helm"]; has {
				t.Errorf("leg %v (%v) exposes helm %v, want none", leg["step"], leg["kind"], leg["helm"])
			}
			continue
		}
		found = true
		if !reflect.DeepEqual(leg["helm"], want) {
			t.Errorf("config leg helm = %v, want %v", leg["helm"], want)
		}
		if _, has := leg["values"]; has {
			t.Errorf("config leg exposes values: %v", leg)
		}
	}
	if !found {
		t.Fatal("no config leg in the run")
	}
}
