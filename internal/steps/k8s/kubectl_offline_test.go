package k8s

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run the offline kubectl commands k8s-apply relies on with the
// real kubectl (no cluster, no kubeconfig). The fake kubectl of the script
// tests cannot catch a wrong belief about what the real one prints; this does.
// They are skipped when kubectl is not on the PATH.

const (
	threeObjects = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: shop\nspec:\n  replicas: 1\n" +
		"---\napiVersion: v1\nkind: Secret\nmetadata:\n  name: creds\ndata:\n  a: Yg==\n" +
		"---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm1\n"
	offlineLabel = "yumdrake.io/apply-set=shop-set"
)

func realKubectl(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("kubectl")
	if err != nil {
		t.Skip("kubectl is not on the PATH")
	}
	return p
}

// offlineKubectl runs the real kubectl with no kubeconfig and returns stdout.
func offlineKubectl(t *testing.T, kubectl string, args ...string) string {
	t.Helper()
	cmd := exec.Command(kubectl, args...) //nolint:gosec // the kubectl found on the PATH, offline commands only
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "KUBECONFIG=" + filepath.Join(t.TempDir(), "none")}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("kubectl %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String()
}

// decodeObjects reads a JSON stream of objects, as kubectl, diff and apply do.
func decodeObjects(t *testing.T, stream string) []map[string]any {
	t.Helper()
	var objs []map[string]any
	dec := json.NewDecoder(strings.NewReader(stream))
	for {
		var o map[string]any
		if err := dec.Decode(&o); errors.Is(err, io.EOF) {
			return objs
		} else if err != nil {
			t.Fatalf("not a JSON stream: %v\n%s", err, stream)
		}
		objs = append(objs, o)
	}
}

func TestKubectlOfflineLabelPatchRoundTrip(t *testing.T) {
	kubectl := realKubectl(t)
	dir := t.TempDir()
	raw := filepath.Join(dir, "raw.yaml")
	if err := os.WriteFile(raw, []byte(threeObjects), 0o600); err != nil {
		t.Fatal(err)
	}

	// The script reads -o json: kubectl's -o yaml of several objects has no
	// separator between them (seen with 1.34), so it would read back as one.
	labelled := offlineKubectl(t, kubectl, "label", "--local", "-f", raw, "--overwrite", "-o", "json", offlineLabel)
	objs := decodeObjects(t, labelled)
	if len(objs) != 3 {
		t.Fatalf("label -o json kept %d objects, want 3:\n%s", len(objs), labelled)
	}
	for _, o := range objs {
		meta, _ := o["metadata"].(map[string]any)
		labels, _ := meta["labels"].(map[string]any)
		if labels["yumdrake.io/apply-set"] != "shop-set" {
			t.Errorf("object without the label: %v", o)
		}
	}

	res := filepath.Join(dir, "render.json")
	if err := os.WriteFile(res, []byte(labelled), 0o600); err != nil {
		t.Fatal(err)
	}
	ids := offlineKubectl(t, kubectl, "patch", "--local", "--type=merge", "-p", "{}", "-f", res, "-o",
		`jsonpath={.apiVersion}|{.kind}|{.metadata.name}|{.metadata.namespace}{"\n"}`)
	if want := "apps/v1|Deployment|web|shop\nv1|Secret|creds|\nv1|ConfigMap|cm1|\n"; ids != want {
		t.Errorf("identities = %q, want %q", ids, want)
	}

	// The labelled render is read back whole by the commands that use it.
	again := offlineKubectl(t, kubectl, "label", "--local", "-f", res, "--overwrite", "-o", "json", "x=y")
	if got := decodeObjects(t, again); len(got) != 3 {
		t.Errorf("reading the labelled JSON back kept %d objects, want 3", len(got))
	}
}

// The real apply render (label, identity listing, hash) with the real offline
// kubectl and a fake cluster for the rest.
func TestKubectlOfflineApplyRender(t *testing.T) {
	kubectl := realKubectl(t)
	setup := func(t *testing.T) *scriptEnv {
		e := applyEnvWith(t, kubectl)
		e.file("ns-res", nsResources)
		e.workspace("src/deploy/1-web.yaml", deployYML)
		e.workspace("src/deploy/2-secret.yaml", secretYML)
		e.workspace("src/deploy/3-cm.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm1\n")
		return e
	}

	t.Run("all objects reach the render hash and the prune set", func(t *testing.T) {
		e := setup(t)
		e.file("get-deployments.apps", "Deployment web o=\n")
		e.file("get-secrets", "Secret creds o=\n")
		e.file("get-configmaps", "ConfigMap cm1 o=\nConfigMap old o=\n")
		e.file("get-services", "")
		ins := inspect(t, e, applyInput(func(in *ScriptInput) { in.Plan.AllowPrune = true }))

		raw := deployYML + "\n---\n" + secretYML + "\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cm1\n\n"
		rawFile := filepath.Join(t.TempDir(), "raw.yaml")
		if err := os.WriteFile(rawFile, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		labelled := offlineKubectl(t, kubectl, "label", "--local", "-f", rawFile, "--overwrite", "-o", "json", offlineLabel)
		if len(decodeObjects(t, labelled)) != 3 {
			t.Fatalf("the reference render lost objects:\n%s", labelled)
		}
		if got := ins.Report[KeyRender]; got != hexSum(labelled) {
			t.Errorf("render hash = %s, want the hash of the 3-object labelled render", got)
		}
		var pruned []string
		for _, o := range ins.Objects {
			if o.Change == "prune" {
				pruned = append(pruned, o.Kind+"/"+o.Name)
			}
		}
		if strings.Join(pruned, ",") != "ConfigMap/old" {
			t.Errorf("prune = %v, want only ConfigMap/old (Deployment web, Secret creds and ConfigMap cm1 are rendered)", pruned)
		}
	})

	t.Run("a refused object that is not the last is still refused", func(t *testing.T) {
		e := setup(t)
		e.workspace("src/deploy/1-web.yaml", strings.Replace(deployYML, "namespace: shop", "namespace: other", 1))
		code, out := e.run(mustScript(t, applyInspectScript, applyInput(nil)), applyOut)
		if code != ExitRefused || !strings.Contains(out, "Deployment/web is in another namespace") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
}

// An object name the identity list cannot carry safely ("|" splits the line,
// a space breaks the later word split) is a render error, not a skewed list.
func TestKubectlOfflineApplyRefusesUnsafeNames(t *testing.T) {
	kubectl := realKubectl(t)
	for name, objName := range map[string]string{"pipe": `"a|b"`, "space": `"a b"`} {
		t.Run(name, func(t *testing.T) {
			e := applyEnvWith(t, kubectl)
			e.file("ns-res", nsResources)
			e.workspace("src/deploy/a.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: "+objName+"\n")
			code, out := e.run(mustScript(t, applyInspectScript, applyInput(nil)), applyOut)
			if code != ExitRender {
				t.Fatalf("exit %d, want %d: %s", code, ExitRender, out)
			}
		})
	}
}
