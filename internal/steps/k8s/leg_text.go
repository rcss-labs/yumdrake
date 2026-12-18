package k8s

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// maxApprovalLines bounds the objects an approval request lists.
const maxApprovalLines = 50

// pickOutputs keeps only the step's fixed outputs of a report.
// The names come from spec.FixedOutputs, so a report key that is not one of
// them never becomes an output.
func pickOutputs(use, do string, report map[string]string) map[string]string {
	var out map[string]string
	// Every fixed output is given, empty when the report lacks it (an HPA
	// scale has no previous_replicas), so a reference to it always resolves.
	for _, key := range spec.FixedOutputs(use, do) {
		if out == nil {
			out = map[string]string{}
		}
		out[key] = report[key]
	}
	return out
}

// jobBase is the name a Job's name is made from.
func jobBase(p manifest.PlannedK8s, stepName string) string {
	switch {
	case p.FromCronJob != "":
		return p.FromCronJob
	case p.CronJob != "":
		return p.CronJob
	}
	return stepName
}

// targetOf is what the step works on, as View.Target shows it.
func targetOf(p manifest.PlannedK8s) string {
	switch p.Use {
	case spec.ActionK8sJob:
		if p.FromCronJob != "" {
			return "cronjob/" + p.FromCronJob
		}
		return p.Manifest
	case spec.ActionK8sRestart, spec.ActionK8sScale:
		return p.Workload
	case spec.ActionK8sWait:
		return strings.Join(p.Workloads, ", ")
	case spec.ActionK8sShutdown, spec.ActionK8sResume:
		return p.Selector
	case spec.ActionK8sApply:
		return "manifests: " + p.Manifests
	case spec.ActionK8sCronJob:
		return "cronjob/" + p.CronJob
	}
	return ""
}

func reportInt(report map[string]string, key string) (int, bool) {
	n, err := strconv.Atoi(report[key])
	return n, err == nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// counts are the numbers an inspection reports: add, change, remove for
// k8s-apply, workloads and CronJobs for shutdown and resume.
func counts(in *Inspection) (add, change, remove, workloads, cronjobs int) {
	if in == nil {
		return
	}
	var ok bool
	add, ok = reportInt(in.Report, "add")
	if !ok {
		for _, o := range in.Objects {
			switch o.Change {
			case "add":
				add++
			case "change":
				change++
			case "remove", "prune":
				remove++
			}
		}
	} else {
		change, _ = reportInt(in.Report, "change")
		remove, _ = reportInt(in.Report, "remove")
	}
	workloads, ok = reportInt(in.Report, "workloads")
	cronjobs, ok2 := reportInt(in.Report, "cronjobs")
	if !ok && !ok2 {
		for _, o := range in.Objects {
			if o.Kind == "CronJob" {
				cronjobs++
			} else {
				workloads++
			}
		}
	}
	return
}

// changingCounts are the workloads and CronJobs a shutdown or resume will
// change: objects already at 0 or suspended are listed but not counted. The
// matched totals stay when the inspection lists no objects.
func changingCounts(in *Inspection, workloads, cronjobs int) (int, int) {
	if in == nil || len(in.Objects) == 0 {
		return workloads, cronjobs
	}
	workloads, cronjobs = 0, 0
	for _, o := range in.Objects {
		switch {
		case o.Change != "change":
		case o.Kind == "CronJob":
			cronjobs++
		case o.Kind == "Deployment" || o.Kind == "StatefulSet":
			workloads++
		}
	}
	return workloads, cronjobs
}

func shortCommit(c string) string { return c[:min(7, len(c))] }

// approvalTitle words the request for the step.
func approvalTitle(p manifest.PlannedK8s, in *Inspection) string {
	where := " in " + p.Namespace + " on " + p.Cluster
	add, change, remove, workloads, cronjobs := counts(in)
	if p.Use == spec.ActionK8sShutdown || p.Use == spec.ActionK8sResume {
		workloads, cronjobs = changingCounts(in, workloads, cronjobs)
	}
	switch p.Use {
	case spec.ActionK8sRestart:
		return "Restart " + p.Workload + where
	case spec.ActionK8sScale:
		return "Scale " + p.Workload + where + scaleChange(p, in)
	case spec.ActionK8sShutdown:
		return "Shut down " + plural(workloads, "workload", "workloads") + " and suspend " + plural(cronjobs, "CronJob", "CronJobs") + where
	case spec.ActionK8sResume:
		return "Resume " + plural(workloads, "workload", "workloads") + " and " + plural(cronjobs, "CronJob", "CronJobs") + where
	case spec.ActionK8sApply:
		title := fmt.Sprintf("Apply manifests%s: %d to add, %d to change, %d to prune", where, add, change, remove)
		if p.Commit != "" {
			title += " (" + shortCommit(p.Commit) + ")"
		}
		return title
	case spec.ActionK8sJob:
		from := p.Manifest
		if p.FromCronJob != "" {
			from = "cronjob/" + p.FromCronJob
		}
		return "Run a Job from " + from + where
	case spec.ActionK8sCronJob:
		verb := map[string]string{spec.K8sCronJobSuspend: "Suspend", spec.K8sCronJobResume: "Resume", spec.K8sCronJobTrigger: "Trigger"}[p.Do]
		return verb + " cronjob/" + p.CronJob + where
	}
	return "Change " + p.Namespace + where
}

// scaleChange is ": 3 → 5", or ": min 2 → 3, max 10 → 12" for an HPA.
func scaleChange(p manifest.PlannedK8s, in *Inspection) string {
	was := func(key string) string {
		if in != nil {
			if v := in.Report[key]; v != "" {
				return v
			}
		}
		return "?"
	}
	if p.Replicas != nil {
		return fmt.Sprintf(": %s → %d", was("previous_replicas"), *p.Replicas)
	}
	var parts []string
	if p.Min != nil {
		parts = append(parts, fmt.Sprintf("min %s → %d", was("previous_min"), *p.Min))
	}
	if p.Max != nil {
		parts = append(parts, fmt.Sprintf("max %s → %d", was("previous_max"), *p.Max))
	}
	return ": " + strings.Join(parts, ", ")
}

// approvalSummary lists the inspected objects, at most maxApprovalLines.
func approvalSummary(p manifest.PlannedK8s, in *Inspection) string {
	if in == nil || len(in.Objects) == 0 {
		return targetOf(p)
	}
	lines := make([]string, 0, maxApprovalLines+1)
	for i, o := range in.Objects {
		if i == maxApprovalLines {
			lines = append(lines, fmt.Sprintf("and %d more", len(in.Objects)-maxApprovalLines))
			break
		}
		line := o.Kind + " " + o.Name
		if o.Change != "" {
			line = o.Change + " " + line
		}
		if o.Replicas != nil && o.Previous != nil {
			line += fmt.Sprintf(": %d → %d", *o.Previous, *o.Replicas)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
