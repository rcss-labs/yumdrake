package spec

// Actions lists every step action a job may use, in documentation order.
var Actions = []string{
	"copy-config", "ecr-promote", "ecs-deploy", "ecs-restart", "verify", "ecs-shutdown", "ecs-resume",
	"s3-action", "git-checkout", "run-code", "s3-publish", "cf-invalidation", "cf-origin", "route53-record", "ec2-action", "asg-action", "rds-action", "events-rule",
	"lambda-deploy", "lambda-invoke", ActionLambdaAlias, ActionLambdaShift, ActionLambdaCheck,
	"ecs-scale", "ecs-run-task", "log-check", "github-workflow", "http-request", "ssm-command",
	"terraducktel-apply", "terraducktel-plan", "terraducktel-drift", UseSnykCheck,
	"slack-message", "approval", "run-job", ActionTerragruntPlan, ActionTerragruntApply,
	ActionHelmDiff, ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall,
	ActionK8sJob, ActionK8sRestart, ActionK8sScale, ActionK8sShutdown, ActionK8sResume, ActionK8sWait, ActionK8sApply, ActionK8sCronJob,
	ActionEKSNodegroup, ActionEKSAddon,
}

// OrchestratorActions are the actions the orchestrator carries out itself while
// advancing a run, because they need what only it holds (the Slack token). No
// runner has an executor for them and their legs are never queued.
//
// run-job is one of them: the orchestrator creates the child run itself, in the
// transaction that records the child's id on the leg.
var OrchestratorActions = []string{"slack-message", "approval", "run-job"}

// RunsOnOrchestrator says whether the orchestrator, not a runner, carries out
// the action.
func RunsOnOrchestrator(use string) bool { return contains(OrchestratorActions, use) }

// InternalActions are step actions a restore run generates. A job file cannot
// use them (the parser only takes Actions), but each is classified for the
// cross-account rule like any other.
var InternalActions = []string{"restore-publish", "restore-lambda", "restore-cf-origin", "restore-route53-record"}

// ActionNeedsVersion says whether a step action works on a version: it copies
// that version's configuration or deploys that version's image. This is the
// single place that rule lives; every other layer asks it. A step of another
// action can still need a version by writing {version}; see Step.NeedsVersion.
func ActionNeedsVersion(use string) bool {
	return use == "copy-config" || use == "ecs-deploy" || use == "ecr-promote"
}

// DeploysImage says whether the step deploys the group's version from the
// service's own ecr_repository: ecs-deploy, ecs-run-task (it runs the service's
// code from a task definition revision with that image) and lambda-deploy
// without a from (the image form). The plan of such a step checks that the
// image exists there, unless an ecr-promote step it needs brings it (see
// Job.PromotionsFor). A new action that deploys the image joins this list, and
// its plan check asks for the promoted image as ecs-deploy's does.
func (s Step) DeploysImage() bool {
	switch s.Use {
	case "ecs-deploy", "ecs-run-task":
		return true
	case "lambda-deploy":
		return s.From == ""
	}
	return false
}

// GroupDeploysImage says whether some step of the group that runs for the
// service deploys the version's image (see Step.DeploysImage). runs says
// whether a step runs for that service.
func (j Job) GroupDeploysImage(groupID string, runs func(Step) bool) bool {
	for _, step := range j.AllSteps() {
		if step.Group == groupID && step.DeploysImage() && runs(step) {
			return true
		}
	}
	return false
}

// GroupHasPromote says whether the group has an ecr-promote step that runs for
// the service.
func (j Job) GroupHasPromote(groupID string, runs func(Step) bool) bool {
	for _, step := range j.AllSteps() {
		if step.Group == groupID && step.Use == "ecr-promote" && runs(step) {
			return true
		}
	}
	return false
}

// PromotionsFor lists the ecr-promote steps of the group that a step deploying
// the version's image needs, directly or through other steps: these bring the
// image the deploy then uses, so the deploy's image check is made against what
// they promote and not against the service's repository, where the image is
// not yet. A promote that no such step waits for does not count: it may run
// next to the deploy, which then deploys what the repository holds now. The
// plan keeps one image per service, so the steps of a group must agree about
// waiting for it (reportMixedPromoteNeeds refuses a group that does not). runs
// says whether a step runs for the service: a promote that its when skips
// brings nothing, and a deploy that is skipped needs nothing.
func (j Job) PromotionsFor(groupID string, runs func(Step) bool) []Step {
	graph := newStepGraph(j.AllSteps())
	var found []Step
	seen := map[string]bool{}
	for _, step := range j.AllSteps() {
		if step.Group != groupID || !step.DeploysImage() || !runs(step) {
			continue
		}
		for _, needed := range graph.neededSameGroup(step) {
			if needed.Use == "ecr-promote" && runs(needed) && !seen[needed.Name] {
				seen[needed.Name] = true
				found = append(found, needed)
			}
		}
	}
	return found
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
// url or with health checks that address instead and needs none.
func (s Step) NeedsECS() bool {
	if s.Use == "verify" {
		return s.URL == "" && !s.Health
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
	for _, step := range j.AllSteps() {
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
// by copy-config; Version by every step that needs a version and by every step
// that deploys the version's image (ecs-run-task runs it, though a group of
// run-task steps alone needs no version).
func (j Job) ServiceWorkFor(groupID string, runs func(Step) bool) ServiceWork {
	var users, running [3]int
	for _, step := range j.AllSteps() {
		if step.Group != groupID {
			continue
		}
		uses := [3]bool{step.NeedsECS() || step.Use == "copy-config", step.Use == "copy-config", step.NeedsVersion() || step.DeploysImage()}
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
