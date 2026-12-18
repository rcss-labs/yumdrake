package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"testing"
)

const (
	applyOut  = ".yumdrake/k8s/step/t1/inspect"
	applyAct  = ".yumdrake/k8s/step/t1/act"
	deployYML = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: shop\nspec:\n  note: MANIFEST-BODY\n"
	secretYML = "apiVersion: v1\nkind: Secret\nmetadata:\n  name: creds\ndata:\n  name: SECRET-VALUE\n"
)

const nsResources = `deployments   deploy  apps/v1   true   Deployment   [create delete list]   all
secrets               v1        true   Secret       [create delete list]
services      svc     v1        true   Service      [create delete list]
configmaps    cm      v1        true   ConfigMap    [create delete list]
events        ev      v1        true   Event        [create delete list]
endpoints     ep      v1        true   Endpoints    [create delete list]
`

const diffOut = `diff -u -N /tmp/LIVE-1/apps.v1.Deployment.shop.web /tmp/MERGED-1/apps.v1.Deployment.shop.web
--- /tmp/LIVE-1/apps.v1.Deployment.shop.web	2024-01-01 00:00:00
+++ /tmp/MERGED-1/apps.v1.Deployment.shop.web	2024-01-01 00:00:00
@@ -1,3 +1,3 @@
-  note: MANIFEST-BODY
+  note: SECRET-VALUE
diff -u -N /tmp/LIVE-1/v1.Service.shop.web.v2 /tmp/MERGED-1/v1.Service.shop.web.v2
--- /tmp/LIVE-1/v1.Service.shop.web.v2	1970-01-01 00:00:00
+++ /tmp/MERGED-1/v1.Service.shop.web.v2	2024-01-01 00:00:00
@@ -0,0 +1,5 @@
+MANIFEST-BODY
`

// fakeLabelAwk and fakePatchAwk make the fake kubectl label and patch the way
// the real one prints offline: with -o json, one object after the other and
// no separator between them (the real kubectl prints none with -o yaml either).
// The label output is one compact JSON object per line, with the manifest text
// kept in "x-raw" so a changed manifest changes the render.
const fakeLabelAwk = `
function esc(s) { gsub(/[\\"]/, "", s); return s }
function val(s) { sub(/^[^:]*:[ ]*/, "", s); gsub(/"/, "", s); return s }
function flush(  m, k) {
  if (kind != "") {
    k = index(lbl, "=")
    m = "\"labels\":{\"" substr(lbl, 1, k - 1) "\":\"" substr(lbl, k + 1) "\"}"
    if (name != "") m = m ",\"name\":\"" name "\""
    if (ns != "") m = m ",\"namespace\":\"" ns "\""
    printf "{\"apiVersion\":\"%s\",\"kind\":\"%s\",\"metadata\":{%s},\"x-raw\":\"%s\"}\n", api, kind, m, raw
  }
  api = ""; kind = ""; name = ""; ns = ""; raw = ""; meta = 0
}
/^---$/ { flush(); next }
{ raw = raw esc($0) "\\n" }
/^[^ #]/ { meta = ($0 ~ /^metadata:/) }
/^apiVersion:/ { api = val($0) }
/^kind:/ { kind = val($0) }
meta && /^  name:/ { name = val($0) }
meta && /^  namespace:/ { ns = val($0) }
END { flush() }`

const fakePatchAwk = `
function g(k,  s) {
  if (match($0, "\"" k "\":\"[^\"]*\"")) return substr($0, RSTART + length(k) + 4, RLENGTH - length(k) - 5)
  return ""
}
{ print g("apiVersion") "|" g("kind") "|" g("name") "|" g("namespace") }`

// fakeLabeled is what the fake kubectl prints for label --local -o json of raw.
func fakeLabeled(raw string) string {
	var out strings.Builder
	field := func(line, key string) string {
		m := regexp.MustCompile(`^` + key + `:[ ]*(.*)$`).FindStringSubmatch(line)
		if m == nil {
			return ""
		}
		return strings.ReplaceAll(m[1], `"`, "")
	}
	var api, kind, name, ns, body string
	meta := false
	flush := func() {
		if kind != "" {
			md := `"labels":{"yumdrake.io/apply-set":"shop-set"}`
			if name != "" {
				md += `,"name":"` + name + `"`
			}
			if ns != "" {
				md += `,"namespace":"` + ns + `"`
			}
			fmt.Fprintf(&out, "{\"apiVersion\":\"%s\",\"kind\":\"%s\",\"metadata\":{%s},\"x-raw\":\"%s\"}\n", api, kind, md, body)
		}
		api, kind, name, ns, body, meta = "", "", "", "", "", false
	}
	for _, line := range strings.Split(strings.TrimSuffix(raw, "\n"), "\n") {
		if line == "---" {
			flush()
			continue
		}
		body += strings.NewReplacer(`\`, "", `"`, "").Replace(line) + `\n`
		if line != "" && line[0] != ' ' && line[0] != '#' {
			meta = strings.HasPrefix(line, "metadata:")
		}
		switch {
		case strings.HasPrefix(line, "apiVersion:"):
			api = field(line, "apiVersion")
		case strings.HasPrefix(line, "kind:"):
			kind = field(line, "kind")
		case meta && strings.HasPrefix(line, "  name:"):
			name = field(line, `  name`)
		case meta && strings.HasPrefix(line, "  namespace:"):
			ns = field(line, `  namespace`)
		}
	}
	flush()
	return out.String()
}

// applyEnv is a script env whose fake kubectl behaves like a cluster for k8s-apply.
func applyEnv(t *testing.T) *scriptEnv { return applyEnvWith(t, "") }

// applyEnvWith runs the offline commands (label, patch, kustomize) through the
// kubectl binary at realKubectl when it is not empty, and through the fake otherwise.
func applyEnvWith(t *testing.T, realKubectl string) *scriptEnv {
	t.Helper()
	e := newScriptEnv(t)
	e.file("ns-res", nsResources)
	e.file("prune-res", nsResources)
	e.file("diff-out", diffOut)
	e.file("diff-rc", "1")
	offline := `
*" label --local "*) awk -v lbl="$yd_last" '` + fakeLabelAwk + `' "$yd_f"; exit 0 ;;
*" patch --local "*) awk '` + fakePatchAwk + `' "$yd_f"; exit 0 ;;
*" kustomize "*) cat "$d/kustomized"; exit 0 ;;`
	if realKubectl != "" {
		offline = `
*" label --local "*|*" patch --local "*|*" kustomize "*) KUBECONFIG=/dev/null exec ` + realKubectl + ` "$@" ;;`
	}
	e.handle(`
yd_prev=; yd_f=; yd_res=; yd_last=
for a in "$@"; do
  [ "$yd_prev" = -f ] && yd_f=$a
  [ "$yd_prev" = get ] && yd_res=$a
  yd_prev=$a; yd_last=$a
done
case " $yd_args " in` + offline + `
*" api-resources "*"--verbs=list,delete"*) cat "$d/prune-res"; exit 0 ;;
*" api-resources "*) cat "$d/ns-res"; exit 0 ;;
*" diff "*) cat "$d/diff-out"; exit "$(cat "$d/diff-rc")" ;;
*" get "*) cat "$d/get-$yd_res" 2>/dev/null; exit 0 ;;
*" apply "*|*" delete "*) [ -f "$d/apply-fails" ] && { echo 'error: boom' >&2; exit 1; }; exit 0 ;;
esac
echo "fake kubectl: unexpected: $*" >&2; exit 64
`)
	return e
}

func applyInput(set func(*ScriptInput)) ScriptInput {
	p := testPlan("k8s-apply")
	p.From, p.Manifests, p.ApplySet = "src", "deploy", "shop-set"
	in := ScriptInput{Plan: p, Out: applyOut}
	if set != nil {
		set(&in)
	}
	return in
}

func mustScript(t *testing.T, f func(ScriptInput) (string, error), in ScriptInput) string {
	t.Helper()
	s, err := f(in)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// inspection reads what an inspect run kept, as the leg would.
func inspection(e *scriptEnv, out string) *Inspection {
	ins := &Inspection{Report: map[string]string{}}
	for _, l := range strings.Split(strings.TrimSpace(e.kept(out, ReportFile)), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			ins.Report[k] = v
		}
	}
	for _, l := range strings.Split(strings.TrimSpace(e.kept(out, ObjectsFile)), "\n") {
		if f := strings.Split(l, "\t"); len(f) == 10 {
			ins.Objects = append(ins.Objects, Object{Kind: f[0], Name: f[1], Change: f[2]})
		}
	}
	return ins
}

func hexSum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func inspect(t *testing.T, e *scriptEnv, in ScriptInput) *Inspection {
	t.Helper()
	if code, out := e.run(mustScript(t, applyInspectScript, in), applyOut); code != 0 {
		t.Fatalf("inspect exit %d: %s", code, out)
	}
	return inspection(e, applyOut)
}

func TestApplyInspectPlainFolder(t *testing.T) {
	e := applyEnv(t)
	e.workspace("src/deploy/b.yaml", secretYML)
	e.workspace("src/deploy/a.yml", deployYML)
	e.workspace("src/deploy/notes.txt", "MANIFEST-BODY")
	e.workspace("src/deploy/sub/c.yaml", "kind: Ignored\n") // not recursive
	ins := inspect(t, e, applyInput(nil))

	want := fakeLabeled(deployYML + "\n---\n" + secretYML + "\n") // sorted: a.yml, b.yaml
	if got := ins.Report[KeyRender]; got != hexSum(want) || strings.Count(want, "\n") != 2 {
		t.Errorf("render = %s, want the hash of the sorted, joined, labelled render", got)
	}
	for k, v := range map[string]string{KeyChanges: "2", "add": "1", "change": "1", "remove": "0"} {
		if ins.Report[k] != v {
			t.Errorf("%s = %q, want %s", k, ins.Report[k], v)
		}
	}
	if len(ins.Objects) != 2 || ins.Objects[0] != (Object{Kind: "Service", Name: "web.v2", Change: "add"}) &&
		ins.Objects[1] != (Object{Kind: "Service", Name: "web.v2", Change: "add"}) {
		t.Errorf("objects = %+v", ins.Objects)
	}
	var label bool
	for _, c := range e.calls() {
		if strings.Contains(c, "label --local") && strings.Contains(c, " -o json ") && strings.HasSuffix(c, "yumdrake.io/apply-set=shop-set") {
			label = true
		}
		if strings.Contains(c, " get ") && !strings.Contains(c, "get namespace ") {
			t.Errorf("no prune, yet kubectl got: %s", c)
		}
	}
	if !label {
		t.Errorf("the render was not labelled offline: %v", e.calls())
	}
}

func TestApplyInspectSingleFile(t *testing.T) {
	e := applyEnv(t)
	e.workspace("src/app.yaml", deployYML)
	ins := inspect(t, e, applyInput(func(in *ScriptInput) { in.Plan.Manifests = "app.yaml" }))
	if ins.Report[KeyRender] != hexSum(fakeLabeled(deployYML)) {
		t.Errorf("render = %s", ins.Report[KeyRender])
	}
}

func TestApplyKustomize(t *testing.T) {
	t.Run("auto-detected", func(t *testing.T) {
		e := applyEnv(t)
		e.workspace("src/deploy/kustomization.yaml", "resources: []\n")
		e.workspace("src/deploy/ignored.yaml", "kind: Ignored\n")
		e.file("kustomized", deployYML)
		ins := inspect(t, e, applyInput(nil))
		if ins.Report[KeyRender] != hexSum(fakeLabeled(deployYML)) {
			t.Errorf("render = %s", ins.Report[KeyRender])
		}
		if !strings.Contains(strings.Join(e.calls(), "\n"), "kustomize ./src/deploy") {
			t.Errorf("calls: %v", e.calls())
		}
	})
	t.Run("explicit without a kustomization file", func(t *testing.T) {
		e := applyEnv(t)
		e.workspace("src/deploy/a.yaml", deployYML)
		in := applyInput(func(in *ScriptInput) { in.Plan.Kustomize = true })
		if code, out := e.run(mustScript(t, applyInspectScript, in), applyOut); code != ExitRender {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("no manifests", func(t *testing.T) {
		e := applyEnv(t)
		e.workspace("src/deploy/notes.txt", "x")
		if code, out := e.run(mustScript(t, applyInspectScript, applyInput(nil)), applyOut); code != ExitRender {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
}

func TestApplyRefused(t *testing.T) {
	for name, tc := range map[string]struct{ manifest, say string }{
		"cluster-scoped": {"apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nmetadata:\n  name: admin\nrules: MANIFEST-BODY\n", "ClusterRole/admin"},
		"namespace":      {strings.Replace(deployYML, "namespace: shop", "namespace: other", 1), "Deployment/web is in another namespace"},
		"list":           {"apiVersion: v1\nkind: List\nmetadata: {}\nitems: MANIFEST-BODY\n", "List kind"},
		"unnamed":        {"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  generateName: x-\n", "has no name"},
	} {
		t.Run(name, func(t *testing.T) {
			e := applyEnv(t)
			e.workspace("src/deploy/a.yaml", tc.manifest)
			for _, mk := range []func(ScriptInput) (string, error){applyInspectScript, func(in ScriptInput) (string, error) {
				in.Inspected = &Inspection{Report: map[string]string{KeyRender: hexSum("x"), KeyRenderDiff: hexSum("y"), "add": "0", "change": "0", "remove": "0"}}
				return applyScript(in)
			}} {
				code, out := e.run(mustScript(t, mk, applyInput(nil)), applyOut)
				if code != ExitRefused || !strings.Contains(out, tc.say) {
					t.Errorf("exit %d, want %d with %q: %s", code, ExitRefused, tc.say, out)
				}
			}
			for _, c := range e.calls() {
				if strings.Contains(c, " diff ") || strings.Contains(c, " apply ") {
					t.Errorf("a refused manifest reached the cluster: %s", c)
				}
			}
		})
	}
}

func TestApplyInspectNoDiff(t *testing.T) {
	e := applyEnv(t)
	e.workspace("src/deploy/a.yaml", deployYML)
	e.file("diff-out", "")
	e.file("diff-rc", "0")
	ins := inspect(t, e, applyInput(nil))
	if ins.Report[KeyChanges] != "0" || len(ins.Objects) != 0 || ins.Report[KeyRender] != hexSum(fakeLabeled(deployYML+"\n")) {
		t.Errorf("inspection = %+v", ins)
	}
}

func TestApplyInspectDiffFailure(t *testing.T) {
	e := applyEnv(t)
	e.workspace("src/deploy/a.yaml", deployYML)
	e.file("diff-rc", "2")
	if code, out := e.run(mustScript(t, applyInspectScript, applyInput(nil)), applyOut); code != ExitKubectl {
		t.Fatalf("exit %d: %s", code, out)
	}
}

// pruneEnv has a labelled ConfigMap "old" to prune, the rendered Deployment
// "web" (kept), an owned ConfigMap (left alone) and kinds a prune never scans.
func pruneEnv(t *testing.T) *scriptEnv {
	e := applyEnv(t)
	e.workspace("src/deploy/a.yaml", deployYML)
	e.file("get-deployments.apps", "Deployment web o=\n")
	e.file("get-configmaps", "ConfigMap old o=\nConfigMap owned o=Deployment\nConfigMap zeta o=\n")
	e.file("get-services", "")
	e.file("get-secrets", "")
	return e
}

func TestApplyPruneCandidates(t *testing.T) {
	t.Run("only with allow prune, only labelled", func(t *testing.T) {
		e := pruneEnv(t)
		ins := inspect(t, e, applyInput(func(in *ScriptInput) { in.Plan.AllowPrune = true }))
		if ins.Report["remove"] != "2" || ins.Report[KeyChanges] != "4" {
			t.Errorf("report = %v", ins.Report)
		}
		if len(ins.Objects) < 2 || ins.Objects[0] != (Object{Kind: "ConfigMap", Name: "old", Change: "prune"}) ||
			ins.Objects[1] != (Object{Kind: "ConfigMap", Name: "zeta", Change: "prune"}) {
			t.Errorf("objects (prune first) = %+v", ins.Objects)
		}
		var gets int
		for _, c := range e.calls() {
			if strings.Contains(c, " get ") && !strings.Contains(c, "get namespace ") {
				gets++
				if !strings.Contains(c, "-l yumdrake.io/apply-set=shop-set") {
					t.Errorf("a prune scan without the label selector: %s", c)
				}
				if strings.Contains(c, "events") || strings.Contains(c, "endpoints") {
					t.Errorf("a kind a prune never scans: %s", c)
				}
			}
		}
		if gets != 4 {
			t.Errorf("gets = %d, want one per scanned kind", gets)
		}
	})
	t.Run("without allow prune nothing is listed", func(t *testing.T) {
		e := pruneEnv(t)
		ins := inspect(t, e, applyInput(nil))
		if ins.Report["remove"] != "0" || ins.Report[KeyChanges] != "2" {
			t.Errorf("report = %v", ins.Report)
		}
		for _, o := range ins.Objects {
			if o.Change == "prune" {
				t.Errorf("listed %+v", o)
			}
		}
	})
}

func TestApplyAct(t *testing.T) {
	prune := func(in *ScriptInput) { in.Plan.AllowPrune = true }
	act := func(t *testing.T, e *scriptEnv, in ScriptInput, ins *Inspection) (int, string) {
		in.Out, in.Inspected = applyAct, ins
		return e.run(mustScript(t, applyScript, in), applyAct)
	}
	noApply := func(t *testing.T, e *scriptEnv) {
		t.Helper()
		for _, c := range e.calls() {
			if strings.Contains(c, " apply ") || strings.Contains(c, " delete ") {
				t.Errorf("changed the cluster: %s", c)
			}
		}
	}

	t.Run("applies and prunes exactly what was inspected", func(t *testing.T) {
		e := pruneEnv(t)
		in := applyInput(prune)
		ins := inspect(t, e, in)
		code, out := act(t, e, in, ins)
		if code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
		var applies, deletes []string
		for _, c := range e.calls() {
			switch {
			case strings.Contains(c, " apply "):
				applies = append(applies, c)
			case strings.Contains(c, " delete "):
				deletes = append(deletes, c)
			}
		}
		if len(applies) != 1 || !strings.HasPrefix(applies[0], "--request-timeout=60s -n shop apply --server-side --field-manager=yumdrake -f ") ||
			strings.Contains(applies[0], "force") {
			t.Errorf("applies = %v", applies)
		}
		wantDel := []string{"--request-timeout=60s -n shop delete ConfigMap -l yumdrake.io/apply-set=shop-set --field-selector metadata.name=old --ignore-not-found", "--request-timeout=60s -n shop delete ConfigMap -l yumdrake.io/apply-set=shop-set --field-selector metadata.name=zeta --ignore-not-found"}
		if strings.Join(deletes, "|") != strings.Join(wantDel, "|") {
			t.Errorf("deletes = %v", deletes)
		}
		want := "add=1\nchange=1\nremove=2\nchanged=true\n"
		if got := e.kept(applyAct, ReportFile); got != want {
			t.Errorf("report = %q", got)
		}
	})

	t.Run("stale: the workspace changed", func(t *testing.T) {
		e := pruneEnv(t)
		in := applyInput(prune)
		ins := inspect(t, e, in)
		e.workspace("src/deploy/a.yaml", deployYML+"  extra: 1\n")
		if code, out := act(t, e, in, ins); code != ExitStale {
			t.Fatalf("exit %d: %s", code, out)
		}
		noApply(t, e)
	})
	t.Run("stale: the diff moved", func(t *testing.T) {
		e := pruneEnv(t)
		in := applyInput(prune)
		ins := inspect(t, e, in)
		e.file("diff-out", strings.SplitAfter(diffOut, "+  note: SECRET-VALUE\n")[0])
		if code, out := act(t, e, in, ins); code != ExitStale {
			t.Fatalf("exit %d: %s", code, out)
		}
		noApply(t, e)
	})
	t.Run("stale: the prune set moved", func(t *testing.T) {
		e := pruneEnv(t)
		in := applyInput(prune)
		ins := inspect(t, e, in)
		e.file("get-configmaps", "ConfigMap old o=\nConfigMap zeta o=\nConfigMap fresh o=\n")
		if code, out := act(t, e, in, ins); code != ExitStale {
			t.Fatalf("exit %d: %s", code, out)
		}
		noApply(t, e)
	})
	t.Run("stale: the same counts but another object to prune", func(t *testing.T) {
		e := pruneEnv(t)
		in := applyInput(prune)
		ins := inspect(t, e, in)
		e.file("get-configmaps", "ConfigMap old o=\nConfigMap other o=\n")
		if code, out := act(t, e, in, ins); code != ExitStale {
			t.Fatalf("exit %d: %s", code, out)
		}
		noApply(t, e)
	})
	t.Run("stale: the same objects but another diff body", func(t *testing.T) {
		e := pruneEnv(t)
		in := applyInput(prune)
		ins := inspect(t, e, in)
		e.file("diff-out", strings.Replace(diffOut, "+  note: SECRET-VALUE", "+  note: ANOTHER-VALUE", 1))
		if code, out := act(t, e, in, ins); code != ExitStale {
			t.Fatalf("exit %d: %s", code, out)
		}
		noApply(t, e)
	})
	t.Run("the diff's temp paths and times moving is not stale", func(t *testing.T) {
		e := pruneEnv(t)
		in := applyInput(prune)
		ins := inspect(t, e, in)
		moved := strings.NewReplacer("LIVE-1", "LIVE-2", "MERGED-1", "MERGED-2", "2024-01-01", "2025-05-05").Replace(diffOut)
		e.file("diff-out", moved)
		if code, out := act(t, e, in, ins); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("act needs the diff hash", func(t *testing.T) {
		e := pruneEnv(t)
		in := applyInput(prune)
		ins := inspect(t, e, in)
		delete(ins.Report, KeyRenderDiff)
		in.Out, in.Inspected = applyAct, ins
		if _, err := applyScript(in); err == nil {
			t.Error("no error")
		}
	})
	t.Run("apply failure", func(t *testing.T) {
		e := pruneEnv(t)
		in := applyInput(nil)
		ins := inspect(t, e, in)
		e.file("apply-fails", "")
		if code, out := act(t, e, in, ins); code != ExitKubectl || strings.Contains(out, "boom\n") && !strings.Contains(out, "error") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("a prune the plan does not allow is not scripted", func(t *testing.T) {
		in := applyInput(nil)
		in.Inspected = &Inspection{Report: map[string]string{KeyRender: hexSum("x"), KeyRenderDiff: hexSum("y"), "add": "0", "change": "0", "remove": "1"},
			Objects: []Object{{Kind: "ConfigMap", Name: "old", Change: "prune"}}}
		if _, err := applyScript(in); err == nil {
			t.Error("no error")
		}
	})
	t.Run("act needs the inspection", func(t *testing.T) {
		if _, err := ActScript(applyInput(nil)); err == nil {
			t.Error("no error")
		}
	})
}

func TestApplyScriptRefusesBadValues(t *testing.T) {
	for name, set := range map[string]func(*ScriptInput){
		"apply set":  func(in *ScriptInput) { in.Plan.ApplySet = "a b'" },
		"escaping":   func(in *ScriptInput) { in.Plan.Manifests = "../x" },
		"empty from": func(in *ScriptInput) { in.Plan.From = "" },
	} {
		if _, err := applyInspectScript(applyInput(set)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// volatileKey matches the metadata lines a server-side dry run fills afresh.
var volatileKey = regexp.MustCompile(`^[-+ ]  (uid|creationTimestamp|resourceVersion|generation):`)

// stripDiffHeaders is the diff body the scripts hash: every line but the
// file headers of each object (diff, ---, +++), which carry temp paths and times.
func stripDiffHeaders(diff string) string {
	var out strings.Builder
	header, added := false, false
	for _, l := range strings.SplitAfter(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff "):
			header, added = true, false
		case strings.HasPrefix(l, "@@ -0,0 "):
			header, added = false, true
		case added:
		case volatileKey.MatchString(l):
		case strings.HasPrefix(l, "@@"):
			header = false
			out.WriteString(l)
		case header && (strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "+++ ")):
		default:
			out.WriteString(l)
		}
	}
	return out.String()
}

// A server-side dry-run create fills a fresh uid, creationTimestamp and
// clusterIP on every call, so an added object's body must not make act stale.
func TestApplyActIgnoresWhatADryRunFillsAfresh(t *testing.T) {
	addDiff := func(uid, ts, ip string) string {
		return diffOut + "diff -u -N /tmp/LIVE-1/v1.Service.shop.api /tmp/MERGED-1/v1.Service.shop.api\n" +
			"--- /tmp/LIVE-1/v1.Service.shop.api\t1970-01-01 00:00:00\n+++ /tmp/MERGED-1/v1.Service.shop.api\t2024-01-01 00:00:00\n" +
			"@@ -0,0 +1,9 @@\n+metadata:\n+  creationTimestamp: \"" + ts + "\"\n+  name: api\n+  uid: " + uid + "\n+spec:\n+  clusterIP: " + ip + "\n+  clusterIPs:\n+  - " + ip + "\n+  type: ClusterIP\n"
	}
	changeUID := func(d, uid, rv string) string {
		return strings.Replace(d, "-  note: MANIFEST-BODY", "   uid: "+uid+"\n   resourceVersion: \""+rv+"\"\n-  note: MANIFEST-BODY", 1)
	}
	run := func(t *testing.T, first, second string) (int, string) {
		e := pruneEnv(t)
		in := applyInput(func(in *ScriptInput) { in.Plan.AllowPrune = true })
		e.file("diff-out", first)
		ins := inspect(t, e, in)
		e.file("diff-out", second)
		in.Out, in.Inspected = applyAct, ins
		return e.run(mustScript(t, applyScript, in), applyAct)
	}
	t.Run("an added object with another uid, timestamp and clusterIP is not stale", func(t *testing.T) {
		if code, out := run(t, addDiff("aaa", "2024-01-01T00:00:00Z", "10.0.0.1"), addDiff("bbb", "2025-02-02T00:00:00Z", "10.0.0.9")); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("a changed object's uid and resourceVersion lines are not stale", func(t *testing.T) {
		if code, out := run(t, changeUID(diffOut, "u1", "1"), changeUID(diffOut, "u1", "2")); code != 0 {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("a changed body of an existing object is stale", func(t *testing.T) {
		first := addDiff("aaa", "t", "10.0.0.1")
		if code, out := run(t, first, strings.Replace(first, "+  note: SECRET-VALUE", "+  note: ANOTHER", 1)); code != ExitStale {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
}

func TestApplyInspectKeepsTheDiffBodyHash(t *testing.T) {
	e := applyEnv(t)
	e.workspace("src/deploy/a.yaml", deployYML)
	ins := inspect(t, e, applyInput(nil))
	want := hexSum(stripDiffHeaders(diffOut))
	if got := ins.Report[KeyRenderDiff]; got != want {
		t.Errorf("%s = %s, want the hash of the diff without its file headers (%s)", KeyRenderDiff, got, want)
	}
	if strings.Contains(stripDiffHeaders(diffOut), "/tmp/") || !strings.Contains(stripDiffHeaders(diffOut), "SECRET-VALUE") {
		t.Fatal("test helper does not strip what it should")
	}
}

// Every object of a multi-object render is checked and kept out of the prune
// set; real kubectl prints no separator between labelled objects.
func TestApplyEveryObjectOfTheRenderCounts(t *testing.T) {
	t.Run("a refused object that is not the last", func(t *testing.T) {
		e := applyEnv(t)
		e.workspace("src/deploy/a.yaml", strings.Replace(deployYML, "namespace: shop", "namespace: other", 1))
		e.workspace("src/deploy/b.yaml", secretYML)
		if code, out := e.run(mustScript(t, applyInspectScript, applyInput(nil)), applyOut); code != ExitRefused || !strings.Contains(out, "Deployment/web is in another namespace") {
			t.Fatalf("exit %d: %s", code, out)
		}
	})
	t.Run("an earlier rendered object is not pruned", func(t *testing.T) {
		e := pruneEnv(t)
		e.workspace("src/deploy/z.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: old\n")
		ins := inspect(t, e, applyInput(func(in *ScriptInput) { in.Plan.AllowPrune = true }))
		for _, o := range ins.Objects {
			if o.Change == "prune" && o.Name == "old" {
				t.Errorf("the rendered ConfigMap old is a prune candidate: %+v", ins.Objects)
			}
		}
		if ins.Report["remove"] != "1" {
			t.Errorf("report = %v", ins.Report)
		}
	})
}
