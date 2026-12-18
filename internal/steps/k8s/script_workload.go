package k8s

import "errors"

// Task W (workloads): k8s-restart, k8s-scale and k8s-wait.

func restartScript(in ScriptInput) (string, error) { return "", errors.New("k8s: not implemented") }
func scaleInspectScript(in ScriptInput) (string, error) {
	return "", errors.New("k8s: not implemented")
}
func scaleScript(in ScriptInput) (string, error) { return "", errors.New("k8s: not implemented") }
func waitScript(in ScriptInput) (string, error)  { return "", errors.New("k8s: not implemented") }
