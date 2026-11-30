package spec

// Actions lists every step action a job may use, in documentation order.
var Actions = []string{"copy-config", "ecs-deploy", "ecs-restart", "verify", "ecs-shutdown", "ecs-resume"}

// ActionNeedsVersion says whether a step action works on a version: it copies
// that version's configuration or deploys that version's image. This is the
// single place that rule lives; every other layer asks it.
func ActionNeedsVersion(use string) bool {
	return use == "copy-config" || use == "ecs-deploy"
}

// GroupNeedsVersion says whether a run must name a version for the group: true
// when any step of the group uses an action that needs one. A group that no step
// covers needs none, because nothing in it deploys a version.
func (j Job) GroupNeedsVersion(groupID string) bool {
	for _, step := range j.Steps {
		if step.Group == groupID && ActionNeedsVersion(step.Use) {
			return true
		}
	}
	return false
}
