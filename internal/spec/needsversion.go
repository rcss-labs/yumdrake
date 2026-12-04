package spec

// Actions lists every step action a job may use, in documentation order.
var Actions = []string{
	"copy-config", "ecs-deploy", "ecs-restart", "verify", "ecs-shutdown", "ecs-resume",
	"s3-action", "git-checkout", "run-code", "s3-publish", "cf-invalidation", "ec2-action", "asg-action", "events-rule",
	"lambda-deploy", "lambda-invoke",
	"ecs-scale", "ecs-run-task",
	"slack-message",
}

// OrchestratorActions are the actions the orchestrator carries out itself while
// advancing a run, because they need what only it holds (the Slack token). No
// runner has an executor for them and their legs are never queued.
var OrchestratorActions = []string{"slack-message"}

// RunsOnOrchestrator says whether the orchestrator, not a runner, carries out
// the action.
func RunsOnOrchestrator(use string) bool { return contains(OrchestratorActions, use) }

// InternalActions are step actions a restore run generates. A job file cannot
// use them (the parser only takes Actions), but each is classified for the
// cross-account rule like any other.
var InternalActions = []string{"restore-publish", "restore-lambda"}

// ActionNeedsVersion says whether a step action works on a version: it copies
// that version's configuration or deploys that version's image. This is the
// single place that rule lives; every other layer asks it. A step of another
// action can still need a version by writing {version}; see Step.NeedsVersion.
func ActionNeedsVersion(use string) bool {
	return use == "copy-config" || use == "ecs-deploy"
}

// ActionNeedsECS says whether a step action acts on an ECS service, so every
// service of its group needs ECS fields in the environment. verify needs them
// only when it has no url; see Step.NeedsECS.
func ActionNeedsECS(use string) bool {
	switch use {
	case "ecs-deploy", "ecs-restart", "ecs-shutdown", "ecs-resume", "ecs-scale", "ecs-run-task":
		return true
	}
	return false
}

// NeedsECS says whether the step acts on an ECS service. A verify step with a
// url checks that address instead and needs none.
func (s Step) NeedsECS() bool {
	if s.Use == "verify" {
		return s.URL == ""
	}
	return ActionNeedsECS(s.Use)
}

// NeedsVersion says whether the step needs a version: its action works on one,
// or a field of the step writes {version}.
func (s Step) NeedsVersion() bool {
	if s.Use == "lambda-deploy" && s.From == "" {
		return true // the image of the group's version
	}
	return ActionNeedsVersion(s.Use) || s.UsesPlaceholder("version")
}

// GroupNeedsVersion says whether a run must name a version for the group: true
// when any step of the group needs one. A group that no step covers needs none,
// because nothing in it deploys a version.
func (j Job) GroupNeedsVersion(groupID string) bool {
	for _, step := range j.Steps {
		if step.Group == groupID && step.NeedsVersion() {
			return true
		}
	}
	return false
}

// ServiceWork says which work at the level of a service, rather than of a step,
// a run does for a service of a group: locking its ECS service, copying its
// config files (their destinations and source accounts) and looking up the
// image and the version.
type ServiceWork struct{ ECS, Config, Version bool }

// ServiceWorkFor works out ServiceWork for a service of the group. runs says
// whether a step runs for that service. Each kind of work is done when a step
// that uses it runs, and also when no step of the group uses it (as it always
// was); it is left out only when steps use it and every one of them is skipped.
// ECS is used by the ECS actions, verify without a url and copy-config; Config
// by copy-config; Version by every step that needs a version.
func (j Job) ServiceWorkFor(groupID string, runs func(Step) bool) ServiceWork {
	var users, running [3]int
	for _, step := range j.Steps {
		if step.Group != groupID {
			continue
		}
		uses := [3]bool{step.NeedsECS() || step.Use == "copy-config", step.Use == "copy-config", step.NeedsVersion()}
		for kind := range uses {
			if !uses[kind] {
				continue
			}
			users[kind]++
			if runs(step) {
				running[kind]++
			}
		}
	}
	take := func(kind int) bool { return users[kind] == 0 || running[kind] > 0 }
	return ServiceWork{ECS: take(0), Config: take(1), Version: take(2)}
}
