//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

const k8sViewJSON = `{"phase":"rolling","workload":"deployment/web","ready":1,"desired":2}`

func TestRunLegShowsK8sViewOnlyForK8sSteps(t *testing.T) {
	f := newRunFixture(t)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	// Both steps carry the same result; only the k8s-restart step may expose the view.
	f.exec(`UPDATE run_steps SET use = 'k8s-restart' WHERE run_id = $1 AND name = 'config'`, id)
	f.exec(`UPDATE run_steps SET use = 'ec2-action' WHERE run_id = $1 AND name = 'deploy'`, id)
	f.exec(`UPDATE legs SET state = 'succeeded', result = '{"k8s":`+k8sViewJSON+`,"manifest":"secret: x"}'
	        WHERE run_id = $1 AND step_id IN (SELECT id FROM run_steps WHERE run_id = $1 AND name IN ('config', 'deploy'))`, id)

	var want any
	if err := json.Unmarshal([]byte(k8sViewJSON), &want); err != nil {
		t.Fatalf("fixture JSON: %v", err)
	}
	got := f.mustDo("GET", runPath(id, ""), nil, http.StatusOK)
	found := false
	for _, raw := range got["legs"].([]any) {
		leg := raw.(map[string]any)
		if leg["step"] != "config" {
			if _, has := leg["k8s"]; has {
				t.Errorf("leg %v (%v) exposes k8s %v, want none", leg["step"], leg["kind"], leg["k8s"])
			}
			continue
		}
		found = true
		if !reflect.DeepEqual(leg["k8s"], want) {
			t.Errorf("config leg k8s = %v, want %v", leg["k8s"], want)
		}
		if _, has := leg["manifest"]; has {
			t.Errorf("config leg exposes manifest: %v", leg)
		}
	}
	if !found {
		t.Fatal("no config leg in the run")
	}
}
