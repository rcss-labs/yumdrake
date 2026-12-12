package engine

import (
	"context"
	"encoding/json"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// A job a run-job step starts is planned with the run that starts it, so its
// plan records, as the previous state of each target, what the targets held
// when the root run was planned. A step ordered before the run-job step may have
// changed a target since (the supported way for a parent and a started job to
// change one service), and the child's check that its targets are unchanged
// since planning would then see the tree's own change as a foreign one.
//
// rebaseOnTree is the one place that says what the tree itself left: when the
// child run is created, the previous state in its plan is the state the last
// done operation of the tree on that target left, if there is one. The child
// then replaces exactly that state, so its own restore goes back to it, and the
// check accepts exactly it. Anything else (someone outside the tree changed the
// service, a step of the tree stopped half-way and left an operation that did
// not end) leaves the planning-time state in place, and the check refuses a
// target that holds anything but it. It is called only for a run a run-job leg
// starts, so no other run can reach it. What the child deploys (the image digest
// and the version) is not touched.
//
// ecs-deploy builds the next task definition from the previous one the plan names
// (it copies that revision and puts the pinned image digest in it), so with the
// rebased previous state the child builds on the revision the tree left, keeping
// whatever the step before it changed in the definition, and not on a revision
// that is no longer the service's. What is deployed is the same: the image digest
// and the version stay those pinned at planning, only the base they are put on is
// the revision the service actually runs.
//
// The targets of runjob_targets.go (a Lambda alias, a CloudFront distribution) follow the same rule; ecs-run-task keeps the task definition pinned at
// planning on purpose, since it runs its own command on an image of its own version.

// treeOperationNames are the operations that change what the check compares: the
// task definition of an ECS service and a config file (here), and the targets of
// runjob_targets.go. "rollback-service-deployment" (a restore that had ECS roll a
// deployment back) is left out on purpose: a restore run is never a child of a
// run-job step (restore.go sets ParentRunID, never StartedByRunID, and the tree
// follows started_by_run_id), so no child plan is rebased on one.
var treeOperationNames = append([]string{"update-service", "put-config"}, treeTargetOperations...)

// rebaseOnTree returns plan with the previous state of each target replaced by
// what the tree left there. parent is the run whose leg starts the child.
func rebaseOnTree(ctx context.Context, db store.DBTX, parent store.Run, plan manifest.Manifest) (manifest.Manifest, error) {
	ops, err := store.TreeDoneOperations(ctx, db, parent.ID, treeOperationNames...)
	if err != nil || len(ops) == 0 {
		return plan, err
	}
	// The last operation on each target wins. The plan of the run that wrote it
	// says which version it put there and which stored copy holds the file.
	type deployed struct {
		taskDefinition string
		runID          int64
	}
	type written struct {
		sha256 string
		runID  int64
	}
	lastDeploy := map[string]deployed{}
	lastWrite := map[string]written{} // by service and destination
	for _, op := range ops {
		switch op.Name {
		case "update-service":
			var moved struct {
				TaskDefinition string `json:"task_definition"`
			}
			// A change of the desired count or of anything but the revision records no revision.
			if json.Unmarshal(op.Intent, &moved) == nil && moved.TaskDefinition != "" {
				lastDeploy[op.Service] = deployed{moved.TaskDefinition, op.RunID}
			}
		case "put-config":
			var put struct {
				Destination string `json:"destination"`
				SHA256      string `json:"sha256"`
			}
			if json.Unmarshal(op.Intent, &put) == nil && put.Destination != "" && put.SHA256 != "" {
				lastWrite[op.Service+"\x00"+put.Destination] = written{put.SHA256, op.RunID}
			}
		}
	}
	plans := map[int64]manifest.Manifest{}
	planOf := func(runID int64) (manifest.Manifest, bool) {
		if found, ok := plans[runID]; ok {
			return found, true
		}
		run, err := store.GetRun(ctx, db, runID)
		if err != nil {
			return manifest.Manifest{}, false
		}
		var m manifest.Manifest
		if json.Unmarshal(run.Manifest, &m) != nil {
			return manifest.Manifest{}, false
		}
		plans[runID] = m
		return m, true
	}
	targets := newTargetState(ops)
	services := make([]manifest.Service, len(plan.Services))
	copy(services, plan.Services)
	for i, service := range services {
		services[i].Steps = targets.rebase(service.Steps)
		if left, ok := lastDeploy[service.Name]; ok {
			services[i].PreviousTaskDefinition = left.taskDefinition
			// The version the service runs is the one the deploy that wrote the
			// revision put there; a run that cannot say leaves it unknown.
			services[i].PreviousVersion = ""
			if writer, ok := planOf(left.runID); ok {
				for _, s := range writer.Services {
					if s.Name == service.Name && s.TargetTaskDefinition == "" {
						services[i].PreviousVersion = s.Version
					}
				}
			}
		}
		config := make([]manifest.ConfigItem, len(service.Config))
		copy(config, service.Config)
		for j, item := range config {
			left, ok := lastWrite[service.Name+"\x00"+item.Destination]
			if !ok {
				continue
			}
			writer, ok := planOf(left.runID)
			if !ok {
				continue
			}
			for _, s := range writer.Services {
				for _, c := range s.Config {
					if s.Name != service.Name || c.Destination != item.Destination || c.SHA256 != left.sha256 || c.ArtifactKey == "" {
						continue
					}
					config[j].PreviousExists, config[j].PreviousSHA256, config[j].PreviousArtifactKey = true, c.SHA256, c.ArtifactKey
					config[j].Change = "changed"
					if config[j].SHA256 == c.SHA256 {
						config[j].Change = "unchanged"
					}
				}
			}
		}
		services[i].Config = config
	}
	plan.Services = services
	return plan, nil
}
