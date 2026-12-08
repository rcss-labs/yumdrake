package spec

// validateOneSnapshotPerGroup refuses a second rds-action snapshot of a group
// in one job. The snapshot name is fixed per run and group, so two snapshots
// would name the same databases and overwrite each other. Every phase counts,
// and the steps are the ones after includes are filled in.
func validateOneSnapshotPerGroup(job Job, add addProblem) {
	snapshotted := map[string]bool{}
	for _, step := range job.AllSteps() {
		if step.Use != "rds-action" || step.Do != "snapshot" {
			continue
		}
		if snapshotted[step.Group] {
			add(step.Line, "step %q also takes a snapshot of group %q: a job takes one snapshot per group", step.Name, step.Group)
			continue
		}
		snapshotted[step.Group] = true
	}
}
