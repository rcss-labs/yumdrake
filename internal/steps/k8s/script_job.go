package k8s

import "errors"

// Task J (Jobs): k8s-job, k8s-cronjob and the cleanup task.

func jobScript(in ScriptInput) (string, error)        { return "", errors.New("k8s: not implemented") }
func cronJobScript(in ScriptInput) (string, error)    { return "", errors.New("k8s: not implemented") }
func jobCleanupScript(in ScriptInput) (string, error) { return "", errors.New("k8s: not implemented") }
