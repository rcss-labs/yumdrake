package spec

// Actions lists every step action a job may use, in documentation order.
var Actions = []string{
	"copy-config", "ecs-deploy", "ecs-restart", "verify", "ecs-shutdown", "ecs-resume",
	"s3-action", "git-checkout", "run-code", "s3-publish", "cf-invalidation", "ec2-action", "asg-action",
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
var InternalActions = []string{"restore-publish"}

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
	case "ecs-deploy", "ecs-restart", "ecs-shutdown", "ecs-resume":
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
