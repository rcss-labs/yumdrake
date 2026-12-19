package spec

import "testing"

func TestActionNeedsVersion(t *testing.T) {
	want := map[string]bool{
		"copy-config":  true,
		"ecs-deploy":   true,
		"ecr-promote":  true,
		"ecs-restart":  false,
		"verify":       false,
		"ecs-shutdown": false,
		"ecs-resume":   false,
		"s3-action":    false,
		"git-checkout": false,
		"run-code":     false,
		"s3-publish":   false,

		"cf-invalidation":  false,
		"cf-origin":        false,
		"route53-record":   false,
		"ec2-action":       false,
		"asg-action":       false,
		"rds-action":       false,
		"ssm-command":      false,
		"lambda-deploy":    false, // only the image form does, by Step.NeedsVersion
		"lambda-invoke":    false,
		"lambda-alias":     false,
		"lambda-shift":     false,
		"lambda-check":     false,
		"events-rule":      false,
		"ecs-scale":        false,
		"ecs-run-task":     false,
		"log-check":        false,
		"github-workflow":  false, // only a field that writes {version}, by Step.NeedsVersion
		"http-request":     false, // only a field that writes {version}, by Step.NeedsVersion
		"slack-message":    false,
		"approval":         false,
		"run-job":          false,
		"terragrunt-plan":  false,
		"terragrunt-apply": false,
		"helm-diff":        false, "helm-upgrade": false, "helm-rollback": false, "helm-uninstall": false,
		"k8s-job": false, "k8s-restart": false, "k8s-scale": false, "k8s-shutdown": false, "k8s-resume": false, "k8s-wait": false, "k8s-apply": false, "k8s-cronjob": false,
		"eks-nodegroup": false, "eks-addon": false,
		"terraducktel-apply": false, "terraducktel-plan": false, "terraducktel-drift": false, "snyk-check": false,
	}
	for use, needs := range want {
		if got := ActionNeedsVersion(use); got != needs {
			t.Errorf("ActionNeedsVersion(%q) = %v, want %v", use, got, needs)
		}
	}
	if len(want) != len(Actions) {
		t.Errorf("Actions lists %d uses, this table %d: keep them together", len(Actions), len(want))
	}
}

func TestGroupNeedsVersion(t *testing.T) {
	job := Job{Steps: []Step{
		{Name: "config", Use: "copy-config", Group: "api"},
		{Name: "restart", Use: "ecs-restart", Group: "api"},
		{Name: "restart-web", Use: "ecs-restart", Group: "web"},
		{Name: "check-web", Use: "verify", Group: "web"},
		{Name: "roll-jobs", Use: "ecs-deploy", Group: "jobs"},
	}}
	for group, want := range map[string]bool{
		"api":     true,  // copy-config makes the whole group need a version
		"web":     false, // restart and verify only
		"jobs":    true,
		"unknown": false, // a group no step covers deploys nothing
	} {
		if got := job.GroupNeedsVersion(group); got != want {
			t.Errorf("GroupNeedsVersion(%q) = %v, want %v", group, got, want)
		}
	}
}
