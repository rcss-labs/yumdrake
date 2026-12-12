//go:build integration

package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

const ecsRolloutResultJSON = `{"task_definition":"td-2","previous_task_definition":"td-1","adopted":false,"rollout":{"strategy":"BLUE_GREEN","status":"IN_PROGRESS","stage":"BAKE_TIME"}}`

func TestRunProgressExposesECSRollout(t *testing.T) {
	f := newRunFixture(t)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	f.exec(`UPDATE run_steps SET use = 'ecs-deploy' WHERE run_id = $1 AND name = 'deploy'`, id)
	f.exec(`UPDATE legs SET state = 'succeeded', result = '`+ecsRolloutResultJSON+`'
	        WHERE run_id = $1 AND step_id IN (SELECT id FROM run_steps WHERE run_id = $1 AND name = 'deploy')`, id)

	var want any
	if err := json.Unmarshal([]byte(`{"strategy":"BLUE_GREEN","status":"IN_PROGRESS","stage":"BAKE_TIME"}`), &want); err != nil {
		t.Fatalf("fixture JSON: %v", err)
	}
	got := f.mustDo("GET", runPath(id, ""), nil, http.StatusOK)
	found := false
	for _, raw := range got["legs"].([]any) {
		leg := raw.(map[string]any)
		if leg["step"] != "deploy" {
			continue
		}
		found = true
		if !reflect.DeepEqual(leg["ecs_rollout"], want) {
			t.Errorf("deploy leg ecs_rollout = %v, want %v", leg["ecs_rollout"], want)
		}
	}
	if !found {
		t.Fatal("no deploy leg in the run")
	}
}

func TestRunProgressExposesLiveECSRolloutFromResume(t *testing.T) {
	f := newRunFixture(t)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	f.exec(`UPDATE run_steps SET use = 'ecs-deploy' WHERE run_id = $1 AND name = 'deploy'`, id)
	f.exec(`UPDATE legs SET state = 'running', resume = '{"task_definition":"td-2","rollout":{"strategy":"BLUE_GREEN","status":"IN_PROGRESS","stage":"BAKE_TIME"}}'
	        WHERE run_id = $1 AND step_id IN (SELECT id FROM run_steps WHERE run_id = $1 AND name = 'deploy')`, id)

	var want any
	if err := json.Unmarshal([]byte(`{"strategy":"BLUE_GREEN","status":"IN_PROGRESS","stage":"BAKE_TIME"}`), &want); err != nil {
		t.Fatalf("fixture JSON: %v", err)
	}
	got := f.mustDo("GET", runPath(id, ""), nil, http.StatusOK)
	found := false
	for _, raw := range got["legs"].([]any) {
		leg := raw.(map[string]any)
		if leg["step"] != "deploy" {
			continue
		}
		found = true
		if !reflect.DeepEqual(leg["ecs_rollout"], want) {
			t.Errorf("running deploy leg ecs_rollout = %v, want %v", leg["ecs_rollout"], want)
		}
	}
	if !found {
		t.Fatal("no deploy leg in the run")
	}
}

func TestRunProgressPrefersResultRolloutOverResume(t *testing.T) {
	f := newRunFixture(t)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	f.exec(`UPDATE run_steps SET use = 'ecs-deploy' WHERE run_id = $1 AND name = 'deploy'`, id)
	f.exec(`UPDATE legs SET state = 'succeeded', result = '`+ecsRolloutResultJSON+`',
	        resume = '{"rollout":{"strategy":"BLUE_GREEN","status":"IN_PROGRESS","stage":"TRAFFIC_SHIFT"}}'
	        WHERE run_id = $1 AND step_id IN (SELECT id FROM run_steps WHERE run_id = $1 AND name = 'deploy')`, id)

	var want any
	if err := json.Unmarshal([]byte(`{"strategy":"BLUE_GREEN","status":"IN_PROGRESS","stage":"BAKE_TIME"}`), &want); err != nil {
		t.Fatalf("fixture JSON: %v", err)
	}
	got := f.mustDo("GET", runPath(id, ""), nil, http.StatusOK)
	for _, raw := range got["legs"].([]any) {
		leg := raw.(map[string]any)
		if leg["step"] != "deploy" {
			continue
		}
		if !reflect.DeepEqual(leg["ecs_rollout"], want) {
			t.Errorf("deploy leg ecs_rollout = %v, want the result's block %v", leg["ecs_rollout"], want)
		}
	}
}

func TestRunProgressOmitsECSRolloutWithoutBlock(t *testing.T) {
	f := newRunFixture(t)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	f.exec(`UPDATE run_steps SET use = 'ecs-deploy' WHERE run_id = $1 AND name = 'deploy'`, id)
	f.exec(`UPDATE legs SET state = 'succeeded', result = '{"task_definition":"td-2","adopted":true}'
	        WHERE run_id = $1 AND step_id IN (SELECT id FROM run_steps WHERE run_id = $1 AND name = 'deploy')`, id)

	got := f.mustDo("GET", runPath(id, ""), nil, http.StatusOK)
	for _, raw := range got["legs"].([]any) {
		leg := raw.(map[string]any)
		if _, has := leg["ecs_rollout"]; has {
			t.Errorf("leg %v (%v) exposes ecs_rollout %v, want none", leg["step"], leg["kind"], leg["ecs_rollout"])
		}
	}
}

func TestRunProgressOmitsECSRolloutForOtherSteps(t *testing.T) {
	f := newRunFixture(t)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	f.exec(`UPDATE run_steps SET use = 'ecs-restart' WHERE run_id = $1 AND name = 'deploy'`, id)
	f.exec(`UPDATE legs SET state = 'succeeded', result = '`+ecsRolloutResultJSON+`'
	        WHERE run_id = $1 AND step_id IN (SELECT id FROM run_steps WHERE run_id = $1 AND name = 'deploy')`, id)

	got := f.mustDo("GET", runPath(id, ""), nil, http.StatusOK)
	for _, raw := range got["legs"].([]any) {
		leg := raw.(map[string]any)
		if _, has := leg["ecs_rollout"]; has {
			t.Errorf("leg %v (%v) exposes ecs_rollout %v, want none", leg["step"], leg["kind"], leg["ecs_rollout"])
		}
	}
}
