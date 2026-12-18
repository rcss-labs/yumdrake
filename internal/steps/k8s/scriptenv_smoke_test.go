package k8s

import (
	"strings"
	"testing"
)

// The shared head: tool, version, namespace and cluster checks.
func TestBuilderHead(t *testing.T) {
	in := ScriptInput{Plan: testPlan("k8s-restart"), Out: testOut}
	b, err := newBuilder(in)
	if err != nil {
		t.Fatal(err)
	}
	b.report(KeyChanges, "'0'")
	script := b.keep()

	t.Run("passes", func(t *testing.T) {
		e := newScriptEnv(t)
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		if got := e.kept(testOut, ReportFile); got != "changes=0\n" {
			t.Errorf("report = %q", got)
		}
	})
	for name, tc := range map[string]struct {
		setup func(*scriptEnv)
		exit  int
	}{
		"wrong kubectl":   {func(e *scriptEnv) { e.file("version", "v1.30.0") }, ExitVersion},
		"no kubectl":      {func(e *scriptEnv) { e.remove("kubectl") }, ExitMissingTool},
		"no diff":         {func(e *scriptEnv) { e.remove("diff") }, ExitMissingTool},
		"no date":         {func(e *scriptEnv) { e.remove("date") }, ExitMissingTool},
		"no sleep":        {func(e *scriptEnv) { e.remove("sleep") }, ExitMissingTool},
		"no cut":          {func(e *scriptEnv) { e.remove("cut") }, ExitMissingTool},
		"cluster refuses": {func(e *scriptEnv) { e.file("eks-fails", "") }, ExitCluster},
		"no namespace":    {func(e *scriptEnv) { e.file("no-namespace", "") }, ExitNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			e := newScriptEnv(t)
			tc.setup(e)
			if code, out := e.run(script, testOut); code != tc.exit {
				t.Fatalf("exit %d, want %d: %s", code, tc.exit, out)
			}
		})
	}
	t.Run("namespace forbidden goes on", func(t *testing.T) {
		// A namespace-scoped access entry cannot get namespaces; only NotFound stops the task.
		e := newScriptEnv(t)
		e.file("namespace-forbidden", "")
		if code, out := e.run(script, testOut); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("default refused", func(t *testing.T) {
		in := in
		in.Plan.Namespace = "default"
		if _, err := newBuilder(in); err == nil || !strings.Contains(err.Error(), "default") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestJobName(t *testing.T) {
	if got := JobName("Nightly_Migrate", 1042, 7, 2); got != "nightly-migrate-yd1042-7-2" {
		t.Errorf("JobName = %q", got)
	}
	long := JobName(strings.Repeat("a", 80), 1, 2, 0)
	if len(long) > 63 || !strings.HasSuffix(long, "-yd1-2-1") {
		t.Errorf("JobName = %q", long)
	}
	if got := JobName("--", 1, 2, 1); got != "job-yd1-2-1" {
		t.Errorf("JobName = %q", got)
	}
}
