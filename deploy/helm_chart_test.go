package deploy

// Render tests for the Helm chart in helm/yumdrake. They run `helm template`
// (a helm binary on PATH, or the image named by YUMDRAKE_TEST_HELM_IMAGE run
// through Docker) and check every rendered object against the deployment rules:
// namespace and labels, requests and limits, pinned images, secrets only from
// existing Secrets, read-only root file systems, probes and selectors.
//
// Without helm or the variable the tests skip, unless YUMDRAKE_HELM_REQUIRED=1
// (set in CI), which makes them fail.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	helmChartDir     = "helm/yumdrake"
	helmMinimalFile  = "testdata/helm/minimal.yaml"
	helmFullFile     = "testdata/helm/full.yaml"
	helmNamespace    = "yumdrake-test"
	helmReleaseName  = "yd"
	helmNamePrefix   = "yd-yumdrake-"
	helmFullRegistry = "123456789012.dkr.ecr.eu-west-1.amazonaws.com/yumdrake/"
)

// renderedObject is one decoded Kubernetes object.
type renderedObject = map[string]any

// envEntry is one container env variable: a plain value or a secretKeyRef.
type envEntry struct {
	Value      string
	SecretName string
	SecretKey  string
	Optional   bool
	FromSecret bool
}

// helmCommand runs helm with args relative to the deploy directory.
func helmCommand(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	var cmd *exec.Cmd
	if helmPath, lookErr := exec.LookPath("helm"); lookErr == nil {
		cmd = exec.CommandContext(ctx, helmPath, args...) //nolint:gosec // helm from PATH, arguments built by the tests
		cmd.Dir = "."
	} else if image := os.Getenv("YUMDRAKE_TEST_HELM_IMAGE"); image != "" {
		deployDir, absErr := filepath.Abs(".")
		if absErr != nil {
			t.Fatalf("resolve the deploy directory: %v", absErr)
		}
		dockerArgs := append([]string{"run", "--rm", "-v", deployDir + ":/deploy:ro", "-w", "/deploy", image}, args...)
		cmd = exec.CommandContext(ctx, "docker", dockerArgs...) //nolint:gosec // the image comes from the test environment
	} else if os.Getenv("YUMDRAKE_HELM_REQUIRED") == "1" {
		t.Fatal("helm is required (YUMDRAKE_HELM_REQUIRED=1) but not on PATH and YUMDRAKE_TEST_HELM_IMAGE is not set")
	} else {
		t.Skip("helm is not on PATH and YUMDRAKE_TEST_HELM_IMAGE is not set")
	}

	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func helmTemplateArgs(valuesFiles []string, set []string) []string {
	args := []string{"template", helmReleaseName, helmChartDir, "--namespace", helmNamespace}
	for _, file := range valuesFiles {
		args = append(args, "-f", file)
	}
	for _, s := range set {
		if strings.HasPrefix(s, "json:") {
			args = append(args, "--set-json", strings.TrimPrefix(s, "json:"))
			continue
		}
		args = append(args, "--set", s)
	}
	return args
}

// renderChart renders the chart. A set entry is "key=value", or
// "json:key=<json>" for --set-json.
func renderChart(t *testing.T, valuesFiles []string, set ...string) []renderedObject {
	t.Helper()
	stdout, stderr, err := helmCommand(t, helmTemplateArgs(valuesFiles, set)...)
	if err != nil {
		t.Fatalf("helm template %v %v failed: %v\n%s", valuesFiles, set, err, stderr)
	}
	decoder := yaml.NewDecoder(strings.NewReader(stdout))
	var objects []renderedObject
	for {
		var object renderedObject
		decodeErr := decoder.Decode(&object)
		if errors.Is(decodeErr, io.EOF) {
			break
		}
		if decodeErr != nil {
			t.Fatalf("decode the rendered output of %v %v: %v", valuesFiles, set, decodeErr)
		}
		if len(object) == 0 {
			continue
		}
		objects = append(objects, object)
	}
	return objects
}

// renderChartError renders a chart that must fail and returns helm's stderr.
func renderChartError(t *testing.T, valuesFiles []string, set ...string) string {
	t.Helper()
	stdout, stderr, err := helmCommand(t, helmTemplateArgs(valuesFiles, set)...)
	if err == nil {
		t.Fatalf("helm template %v %v succeeded, want a failure; output:\n%s", valuesFiles, set, stdout)
	}
	return stderr
}

// messageNamesValue reports whether a helm error names a value, either as its
// dotted path (template checks) or as a JSON pointer (schema checks).
func messageNamesValue(message, dottedPath string) bool {
	return strings.Contains(message, dottedPath) || strings.Contains(message, "/"+strings.ReplaceAll(dottedPath, ".", "/"))
}

func dig(value any, path ...any) any {
	for _, step := range path {
		switch key := step.(type) {
		case string:
			m, ok := value.(map[string]any)
			if !ok {
				return nil
			}
			value = m[key]
		case int:
			list, ok := value.([]any)
			if !ok || key < 0 || key >= len(list) {
				return nil
			}
			value = list[key]
		default:
			return nil
		}
	}
	return value
}

func asString(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

func asList(value any) []any {
	list, _ := value.([]any)
	return list
}

func asMap(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

func stringMap(value any) map[string]string {
	result := map[string]string{}
	for k, v := range asMap(value) {
		result[k] = asString(v)
	}
	return result
}

func objectKind(o renderedObject) string { return asString(o["kind"]) }

func objectName(o renderedObject) string { return asString(dig(o, "metadata", "name")) }

func objectLabel(o renderedObject) map[string]string {
	return stringMap(dig(o, "metadata", "labels"))
}

func objectDescription(o renderedObject) string {
	return objectKind(o) + "/" + objectName(o)
}

func objectComponent(o renderedObject) string {
	return objectLabel(o)["app.kubernetes.io/component"]
}

func isPodWorkload(o renderedObject) bool {
	kind := objectKind(o)
	return kind == "Deployment" || kind == "Job"
}

func podSpec(o renderedObject) map[string]any {
	if !isPodWorkload(o) {
		return nil
	}
	return asMap(dig(o, "spec", "template", "spec"))
}

func podLabels(o renderedObject) map[string]string {
	return stringMap(dig(o, "spec", "template", "metadata", "labels"))
}

// containersOf returns the containers and init containers of a Deployment or Job.
func containersOf(o renderedObject) []map[string]any {
	spec := podSpec(o)
	var result []map[string]any
	for _, key := range []string{"initContainers", "containers"} {
		for _, c := range asList(spec[key]) {
			if m := asMap(c); m != nil {
				result = append(result, m)
			}
		}
	}
	return result
}

func mainContainer(t *testing.T, o renderedObject) map[string]any {
	t.Helper()
	containers := asList(dig(o, "spec", "template", "spec", "containers"))
	if len(containers) == 0 {
		t.Fatalf("%s has no containers", objectDescription(o))
	}
	return asMap(containers[0])
}

func envOf(container map[string]any) map[string]envEntry {
	result := map[string]envEntry{}
	for _, item := range asList(container["env"]) {
		name := asString(dig(item, "name"))
		entry := envEntry{Value: asString(dig(item, "value"))}
		if ref := asMap(dig(item, "valueFrom", "secretKeyRef")); ref != nil {
			entry.FromSecret = true
			entry.SecretName = asString(ref["name"])
			entry.SecretKey = asString(ref["key"])
			entry.Optional = ref["optional"] == true
		}
		result[name] = entry
	}
	return result
}

func envNames(container map[string]any) []string {
	var names []string
	for name := range envOf(container) {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func objectsOfKind(objects []renderedObject, kind string) []renderedObject {
	var result []renderedObject
	for _, o := range objects {
		if objectKind(o) == kind {
			result = append(result, o)
		}
	}
	return result
}

// findObject returns the object of a kind and name, or nil.
func findObject(objects []renderedObject, kind, name string) renderedObject {
	for _, o := range objects {
		if objectKind(o) == kind && objectName(o) == name {
			return o
		}
	}
	return nil
}

func mustFindObject(t *testing.T, objects []renderedObject, kind, component string) renderedObject {
	t.Helper()
	name := helmNamePrefix + component
	o := findObject(objects, kind, name)
	if o == nil {
		var have []string
		for _, other := range objects {
			have = append(have, objectDescription(other))
		}
		t.Fatalf("no %s/%s rendered; have %v", kind, name, have)
	}
	return o
}

// requireBaseObjects fails when the objects every install must have are
// missing, so a rule loop over an empty render cannot pass vacuously.
func requireBaseObjects(t *testing.T, objects []renderedObject) {
	t.Helper()
	mustFindObject(t, objects, "Deployment", "orchestrator")
	mustFindObject(t, objects, "Deployment", "runner")
	mustFindObject(t, objects, "Job", "migrate")
	mustFindObject(t, objects, "Service", "orchestrator")
}

func isSubset(subset, whole map[string]string) bool {
	if len(subset) == 0 {
		return false
	}
	for k, v := range subset {
		if whole[k] != v {
			return false
		}
	}
	return true
}

func readHelmValues(t *testing.T, path string) map[string]any {
	t.Helper()
	var values map[string]any
	if err := yaml.Unmarshal([]byte(readFile(t, path)), &values); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return values
}

func valuesFiles() []string { return []string{helmMinimalFile, helmFullFile} }

func TestHelmEveryResourceHasNamespaceAndLabels(t *testing.T) {
	t.Parallel()
	for _, file := range valuesFiles() {
		values := readHelmValues(t, file)
		objects := renderChart(t, []string{file})
		requireBaseObjects(t, objects)
		for _, o := range objects {
			assertNamespaceAndLabels(t, file, objectDescription(o), asString(dig(o, "metadata", "namespace")), objectLabel(o), values)
			if isPodWorkload(o) {
				assertNamespaceAndLabels(t, file, objectDescription(o)+" pod template", helmNamespace, podLabels(o), values)
			}
		}
	}
}

func assertNamespaceAndLabels(t *testing.T, file, what, namespace string, labels map[string]string, values map[string]any) {
	t.Helper()
	if namespace != helmNamespace {
		t.Errorf("%s: %s has namespace %q, want %q", file, what, namespace, helmNamespace)
	}
	want := map[string]string{
		"app":   "yumdrake",
		"env":   asString(values["env"]),
		"owner": asString(values["owner"]),
	}
	for key, value := range want {
		if labels[key] != value {
			t.Errorf("%s: %s has label %s=%q, want %q", file, what, key, labels[key], value)
		}
	}
}

func TestHelmEveryContainerHasRequestsAndLimits(t *testing.T) {
	t.Parallel()
	for _, file := range valuesFiles() {
		objects := renderChart(t, []string{file})
		requireBaseObjects(t, objects)
		for _, o := range objects {
			for _, c := range containersOf(o) {
				for _, section := range []string{"requests", "limits"} {
					for _, resource := range []string{"cpu", "memory"} {
						if asString(dig(c, "resources", section, resource)) == "" {
							t.Errorf("%s: %s container %s has no resources.%s.%s", file, objectDescription(o), asString(c["name"]), section, resource)
						}
					}
				}
			}
		}
	}
}

func TestHelmImagesArePinned(t *testing.T) {
	t.Parallel()
	for _, file := range valuesFiles() {
		objects := renderChart(t, []string{file})
		requireBaseObjects(t, objects)
		count := 0
		for _, o := range objects {
			for _, c := range containersOf(o) {
				count++
				image := asString(c["image"])
				if !strings.HasSuffix(image, ":v1.2.3") {
					t.Errorf("%s: %s container %s image %q does not end in :v1.2.3", file, objectDescription(o), asString(c["name"]), image)
				}
				if strings.Contains(strings.ToLower(image), "latest") {
					t.Errorf("%s: %s container %s image %q contains latest", file, objectDescription(o), asString(c["name"]), image)
				}
				if file == helmFullFile && !strings.HasPrefix(image, helmFullRegistry) {
					t.Errorf("%s: %s container %s image %q does not start with %q", file, objectDescription(o), asString(c["name"]), image, helmFullRegistry)
				}
			}
		}
		if count == 0 {
			t.Errorf("%s: no containers rendered", file)
		}
	}
}

func TestHelmRefusesLatestOrMissingTag(t *testing.T) {
	t.Parallel()
	for _, tag := range []string{"latest", "LATEST", ""} {
		message := renderChartError(t, []string{helmMinimalFile}, "image.tag="+tag)
		if !messageNamesValue(message, "image.tag") {
			t.Errorf("image.tag=%q: error does not name image.tag:\n%s", tag, message)
		}
	}
}

func TestHelmRequiredValues(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		set  []string
		want string
	}{
		{"env", []string{"env="}, "env"},
		{"owner", []string{"owner="}, "owner"},
		{"publicURL", []string{"publicURL="}, "publicURL"},
		{"database.host", []string{"database.host="}, "database.host"},
		{"valkey.addr", []string{"valkey.addr="}, "valkey.addr"},
		{"runner.artifacts.bucket", []string{"runner.artifacts.bucket="}, "runner.artifacts.bucket"},
		{"secrets.kmsKeyId", []string{"secrets.mode=kms"}, "kmsKeyId"},
	}
	for _, tc := range cases {
		message := renderChartError(t, []string{helmMinimalFile}, tc.set...)
		if !messageNamesValue(message, tc.want) {
			t.Errorf("%s: error does not name %s:\n%s", tc.name, tc.want, message)
		}
	}
}

func TestHelmPublicURLScheme(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"http://yumdrake.example.com", "ftp://yumdrake.example.com", "http://localhost.example.com", "yumdrake.example.com"} {
		message := renderChartError(t, []string{helmMinimalFile}, "publicURL="+bad)
		if !messageNamesValue(message, "publicURL") {
			t.Errorf("publicURL=%q: error does not name publicURL:\n%s", bad, message)
		}
	}
	for _, good := range []string{"https://yumdrake.example.com", "http://localhost:8080", "http://127.0.0.1", "http://localhost/"} {
		renderChart(t, []string{helmMinimalFile}, "publicURL="+good)
	}
}

// sensitiveEnvMarkers are the name fragments of variables that hold a secret.
var sensitiveEnvMarkers = []string{"PASSWORD", "SECRET", "TOKEN", "SHARED_KEY", "API_KEY", "PUBLIC_KEY"}

// nonSecretEnvNames contain a marker but hold a plain setting.
var nonSecretEnvNames = map[string]bool{
	"YUMDRAKE_SECRETS_MODE":    true,
	"YUMDRAKE_SECRETS_ACCOUNT": true,
	"YUMDRAKE_SECRETS_PREFIX":  true,
}

func isSensitiveEnvName(name string) bool {
	if nonSecretEnvNames[name] {
		return false
	}
	for _, marker := range sensitiveEnvMarkers {
		if strings.Contains(name, marker) {
			return true
		}
	}
	return false
}

func TestHelmRefusesInlineSecretInExtraEnv(t *testing.T) {
	t.Parallel()
	setExtraEnv := func(component, entries string) []string {
		return []string{"json:" + component + ".extraEnv=" + entries}
	}
	// The assistant and its keys are only rendered when it is on.
	base := func(component string) []string {
		if component == "assistant" {
			return []string{"assistant.enabled=true"}
		}
		return nil
	}
	failures := []struct {
		name, component, entries, wantVariable string
	}{
		{"inline password", "orchestrator", `[{"name":"PGPASSWORD","value":"x"}]`, "PGPASSWORD"},
		{"inline token", "runner", `[{"name":"MY_SERVICE_TOKEN","value":"x"}]`, "MY_SERVICE_TOKEN"},
		{"inline api key", "assistant", `[{"name":"SOME_API_KEY","value":"x"}]`, "SOME_API_KEY"},
		{"inline secret", "orchestrator", `[{"name":"DB_SECRET","value":"x"}]`, "DB_SECRET"},
		{"inline shared key", "runner", `[{"name":"X_SHARED_KEY","value":"x"}]`, "X_SHARED_KEY"},
		{"inline public key", "orchestrator", `[{"name":"X_PUBLIC_KEY","value":"x"}]`, "X_PUBLIC_KEY"},
		{"duplicate PGPASSWORD through valueFrom", "orchestrator",
			`[{"name":"PGPASSWORD","valueFrom":{"secretKeyRef":{"name":"mine","key":"pw"}}}]`, "PGPASSWORD"},
		{"duplicate runner Valkey password", "runner",
			`[{"name":"YUMDRAKE_VALKEY_PASSWORD","valueFrom":{"secretKeyRef":{"name":"mine","key":"pw"}}}]`, "YUMDRAKE_VALKEY_PASSWORD"},
		{"duplicate database URL", "runner", `[{"name":"YUMDRAKE_DATABASE_URL","value":"postgres://x"}]`, "YUMDRAKE_DATABASE_URL"},
		{"duplicate assistant database URL", "assistant", `[{"name":"YUMDRAKE_ASSISTANT_DATABASE_URL","value":"postgres://x"}]`, "YUMDRAKE_ASSISTANT_DATABASE_URL"},
		{"duplicate local key", "orchestrator",
			`[{"name":"YUMDRAKE_LOCAL_SECRET_KEY","valueFrom":{"secretKeyRef":{"name":"mine","key":"k"}}}]`, "YUMDRAKE_LOCAL_SECRET_KEY"},
		{"duplicate metrics token", "orchestrator",
			`[{"name":"YUMDRAKE_METRICS_TOKEN","valueFrom":{"secretKeyRef":{"name":"mine","key":"k"}}}]`, "YUMDRAKE_METRICS_TOKEN"},
		{"duplicate provider key", "assistant",
			`[{"name":"YUMDRAKE_ASSISTANT_OPENAI_API_KEY","valueFrom":{"secretKeyRef":{"name":"mine","key":"k"}}}]`, "YUMDRAKE_ASSISTANT_OPENAI_API_KEY"},
	}
	for _, tc := range failures {
		set := append(base(tc.component), setExtraEnv(tc.component, tc.entries)...)
		message := renderChartError(t, []string{helmMinimalFile}, set...)
		if !messageNamesValue(message, tc.component+".extraEnv") || !strings.Contains(message, tc.wantVariable) {
			t.Errorf("%s: error does not name %s.extraEnv and %s:\n%s", tc.name, tc.component, tc.wantVariable, message)
		}
	}

	allowed := []struct {
		name, component, entries, wantVariable string
	}{
		{"plain setting", "orchestrator", `[{"name":"YUMDRAKE_LIMIT_PER_ACCOUNT","value":"4"}]`, "YUMDRAKE_LIMIT_PER_ACCOUNT"},
		{"secrets mode is a setting", "runner", `[{"name":"YUMDRAKE_SECRETS_MODE","value":"local"}]`, "YUMDRAKE_SECRETS_MODE"},
		{"secrets account is a setting", "runner", `[{"name":"YUMDRAKE_SECRETS_ACCOUNT","value":"123456789012"}]`, "YUMDRAKE_SECRETS_ACCOUNT"},
		{"secrets prefix is a setting", "orchestrator", `[{"name":"YUMDRAKE_SECRETS_PREFIX","value":"jobs/"}]`, "YUMDRAKE_SECRETS_PREFIX"},
		{"new name from a Secret", "orchestrator",
			`[{"name":"YUMDRAKE_EXTRA_TOKEN","valueFrom":{"secretKeyRef":{"name":"mine","key":"k"}}}]`, "YUMDRAKE_EXTRA_TOKEN"},
	}
	for _, tc := range allowed {
		set := append(base(tc.component), setExtraEnv(tc.component, tc.entries)...)
		objects := renderChart(t, []string{helmMinimalFile}, set...)
		container := mainContainer(t, mustFindObject(t, objects, "Deployment", tc.component))
		if _, ok := envOf(container)[tc.wantVariable]; !ok {
			t.Errorf("%s: %s is not in the %s container", tc.name, tc.wantVariable, tc.component)
		}
	}
}

func TestHelmSecretsComeFromExistingSecrets(t *testing.T) {
	t.Parallel()
	existingSecrets := map[string]string{
		"orchestrator": "yumdrake-orchestrator",
		"runner":       "yumdrake-runner",
		"migrate":      "yumdrake-migrate",
		"assistant":    "yumdrake-assistant",
	}
	for _, file := range valuesFiles() {
		objects := renderChart(t, []string{file})
		requireBaseObjects(t, objects)
		if secrets := objectsOfKind(objects, "Secret"); len(secrets) > 0 {
			t.Errorf("%s: the chart renders %d Secret objects, want none", file, len(secrets))
		}
		for _, o := range objects {
			component := objectComponent(o)
			for _, c := range containersOf(o) {
				for name, entry := range envOf(c) {
					if !isSensitiveEnvName(name) {
						continue
					}
					what := fmt.Sprintf("%s: %s env %s", file, objectDescription(o), name)
					if !entry.FromSecret {
						t.Errorf("%s is not a secretKeyRef (value %q)", what, entry.Value)
						continue
					}
					if entry.SecretName != existingSecrets[component] {
						t.Errorf("%s reads Secret %q, want %q", what, entry.SecretName, existingSecrets[component])
					}
				}
			}
		}
	}
}

func TestHelmSecretKeysStayWithTheirService(t *testing.T) {
	t.Parallel()
	objects := renderChart(t, []string{helmMinimalFile}, "assistant.enabled=true")
	requireBaseObjects(t, objects)
	mustFindObject(t, objects, "Deployment", "assistant")
	for _, o := range objects {
		if !isPodWorkload(o) {
			continue
		}
		component := objectComponent(o)
		env := envOf(mainContainer(t, o))
		has := func(name string) bool { _, ok := env[name]; return ok }
		switch component {
		case "orchestrator":
			if has("YUMDRAKE_LOCAL_RUNNER_SECRET_KEY") {
				t.Errorf("orchestrator has YUMDRAKE_LOCAL_RUNNER_SECRET_KEY")
			}
		case "runner":
			for _, name := range []string{"YUMDRAKE_LOCAL_SECRET_KEY", "YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY"} {
				if has(name) {
					t.Errorf("runner has %s", name)
				}
			}
		case "assistant":
			for _, name := range envNames(mainContainer(t, o)) {
				if strings.HasPrefix(name, "YUMDRAKE_LOCAL_") {
					t.Errorf("assistant has %s", name)
				}
			}
		case "migrate":
			for _, name := range []string{"YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD", "YUMDRAKE_RUNNER_DATABASE_PASSWORD"} {
				if !has(name) {
					t.Errorf("migrate Job lacks %s", name)
				}
			}
			continue
		}
		for _, name := range envNames(mainContainer(t, o)) {
			if strings.HasSuffix(name, "_DATABASE_PASSWORD") {
				t.Errorf("%s has %s; only the migrate Job may", component, name)
			}
		}
	}

	full := renderChart(t, []string{helmFullFile})
	requireBaseObjects(t, full)
	for _, o := range full {
		if !isPodWorkload(o) {
			continue
		}
		component := objectComponent(o)
		env := envOf(mainContainer(t, o))
		for _, name := range envNames(mainContainer(t, o)) {
			if strings.HasPrefix(name, "YUMDRAKE_LOCAL_") {
				t.Errorf("kms mode: %s has %s", component, name)
			}
		}
		switch component {
		case "orchestrator", "runner", "migrate":
			if _, ok := env["YUMDRAKE_KMS_KEY_ID"]; !ok {
				t.Errorf("kms mode: %s lacks YUMDRAKE_KMS_KEY_ID", component)
			}
		}
	}
}

func TestHelmDatabaseURLs(t *testing.T) {
	t.Parallel()
	objects := renderChart(t, []string{helmMinimalFile}, "assistant.enabled=true")
	requireBaseObjects(t, objects)
	cases := []struct {
		kind, component, variable, user string
	}{
		{"Deployment", "orchestrator", "YUMDRAKE_DATABASE_URL", "yumdrake_orchestrator"},
		{"Deployment", "runner", "YUMDRAKE_DATABASE_URL", "yumdrake_runner"},
		{"Job", "migrate", "YUMDRAKE_DATABASE_URL", "yumdrake"},
		{"Deployment", "assistant", "YUMDRAKE_ASSISTANT_DATABASE_URL", "yumdrake_assistant"},
	}
	for _, tc := range cases {
		o := mustFindObject(t, objects, tc.kind, tc.component)
		want := "postgres://" + tc.user + "@postgres.example.internal:5432/yumdrake?sslmode=require"
		got := envOf(mainContainer(t, o))[tc.variable].Value
		if got != want {
			t.Errorf("%s %s = %q, want %q", tc.component, tc.variable, got, want)
		}
	}
	for _, o := range objects {
		for _, c := range containersOf(o) {
			for name, entry := range envOf(c) {
				if !strings.HasPrefix(entry.Value, "postgres://") {
					continue
				}
				parsed, err := url.Parse(entry.Value)
				if err != nil {
					t.Errorf("%s env %s is not a URL: %v", objectDescription(o), name, err)
					continue
				}
				if _, hasPassword := parsed.User.Password(); hasPassword {
					t.Errorf("%s env %s carries a password", objectDescription(o), name)
				}
			}
		}
	}
}

func TestHelmProbes(t *testing.T) {
	t.Parallel()
	objects := renderChart(t, []string{helmFullFile})
	cases := []struct {
		component, port string
	}{
		{"orchestrator", "http"},
		{"runner", "health"},
		{"assistant", "http"},
	}
	probes := []struct {
		field, path                string
		period, timeout, threshold string
	}{
		{"startupProbe", "/healthz", "5", "", "24"},
		{"livenessProbe", "/healthz", "10", "3", "3"},
		{"readinessProbe", "/readyz", "10", "3", "3"},
	}
	for _, tc := range cases {
		container := mainContainer(t, mustFindObject(t, objects, "Deployment", tc.component))
		for _, p := range probes {
			what := tc.component + " " + p.field
			probe := asMap(container[p.field])
			if probe == nil {
				t.Errorf("%s is missing", what)
				continue
			}
			if got := asString(dig(probe, "httpGet", "path")); got != p.path {
				t.Errorf("%s path = %q, want %q", what, got, p.path)
			}
			if got := asString(dig(probe, "httpGet", "port")); got != tc.port {
				t.Errorf("%s port = %q, want %q", what, got, tc.port)
			}
			if got := asString(probe["periodSeconds"]); got != p.period {
				t.Errorf("%s periodSeconds = %q, want %q", what, got, p.period)
			}
			if p.timeout != "" {
				if got := asString(probe["timeoutSeconds"]); got != p.timeout {
					t.Errorf("%s timeoutSeconds = %q, want %q", what, got, p.timeout)
				}
			}
			if got := asString(probe["failureThreshold"]); got != p.threshold {
				t.Errorf("%s failureThreshold = %q, want %q", what, got, p.threshold)
			}
		}
	}
	runnerEnv := envOf(mainContainer(t, mustFindObject(t, objects, "Deployment", "runner")))
	if got := runnerEnv["YUMDRAKE_HEALTH_ADDR"].Value; got != ":8081" {
		t.Errorf("runner YUMDRAKE_HEALTH_ADDR = %q, want \":8081\"", got)
	}
}

// portsByName maps a container's or Service's port names to their numbers.
func portsByName(ports any, numberKey string) map[string]string {
	result := map[string]string{}
	for _, p := range asList(ports) {
		result[asString(dig(p, "name"))] = asString(dig(p, numberKey))
	}
	return result
}

func TestHelmMetricsPort(t *testing.T) {
	t.Parallel()
	check := func(name string, objects []renderedObject, wantOutputs string) {
		t.Helper()
		container := mainContainer(t, mustFindObject(t, objects, "Deployment", "orchestrator"))
		service := mustFindObject(t, objects, "Service", "orchestrator")
		metricsService := findObject(objects, "Service", helmNamePrefix+"orchestrator-metrics")
		containerPort, hasContainerPort := portsByName(container["ports"], "containerPort")["metrics"]
		if _, ok := portsByName(dig(service, "spec", "ports"), "port")["metrics"]; ok {
			t.Errorf("%s: the main orchestrator Service exposes the metrics port", name)
		}
		env, hasEnv := envOf(container)["YUMDRAKE_METRICS"]
		if wantOutputs == "" {
			if hasContainerPort {
				t.Errorf("%s: container has a metrics port", name)
			}
			if metricsService != nil {
				t.Errorf("%s: a metrics Service exists", name)
			}
			if hasEnv {
				t.Errorf("%s: YUMDRAKE_METRICS is set to %q", name, env.Value)
			}
			return
		}
		if containerPort != "9464" {
			t.Errorf("%s: container metrics port = %q, want 9464", name, containerPort)
		}
		if metricsService == nil {
			t.Errorf("%s: no yd-yumdrake-orchestrator-metrics Service", name)
		} else {
			if got := asString(dig(metricsService, "spec", "type")); got != "ClusterIP" && got != "" {
				t.Errorf("%s: metrics Service type = %q, want ClusterIP", name, got)
			}
			ports := asList(dig(metricsService, "spec", "ports"))
			if len(ports) != 1 || asString(dig(ports[0], "name")) != "metrics" ||
				asString(dig(ports[0], "port")) != "9464" || asString(dig(ports[0], "targetPort")) != "metrics" {
				t.Errorf("%s: metrics Service ports = %v, want only metrics 9464 -> metrics", name, ports)
			}
			if !reflect.DeepEqual(stringMap(dig(metricsService, "spec", "selector")), stringMap(dig(service, "spec", "selector"))) {
				t.Errorf("%s: metrics Service selector differs from the orchestrator Service's", name)
			}
		}
		if env.Value != wantOutputs {
			t.Errorf("%s: YUMDRAKE_METRICS = %q, want %q", name, env.Value, wantOutputs)
		}
	}
	check("minimal", renderChart(t, []string{helmMinimalFile}), "prometheus")
	check("full", renderChart(t, []string{helmFullFile}), "prometheus,emf")
	check("metrics off", renderChart(t, []string{helmMinimalFile}, "json:metrics.outputs=[]"), "")
}

func TestHelmServiceSelectsItsPods(t *testing.T) {
	t.Parallel()
	objects := renderChart(t, []string{helmFullFile})
	requireBaseObjects(t, objects)
	services := objectsOfKind(objects, "Service")
	if len(services) < 2 {
		t.Fatalf("got %d Services, want the orchestrator's and the assistant's", len(services))
	}
	deployments := objectsOfKind(objects, "Deployment")
	for _, d := range deployments {
		selector := stringMap(dig(d, "spec", "selector", "matchLabels"))
		if !isSubset(selector, podLabels(d)) {
			t.Errorf("%s selector %v does not match its pod labels %v", objectDescription(d), selector, podLabels(d))
		}
	}
	for _, s := range services {
		selector := stringMap(dig(s, "spec", "selector"))
		matched := 0
		for _, d := range deployments {
			if isSubset(selector, podLabels(d)) {
				matched++
				if objectComponent(d) != objectComponent(s) {
					t.Errorf("%s selects the pods of %s", objectDescription(s), objectDescription(d))
				}
			}
		}
		if matched != 1 {
			t.Errorf("%s selector %v matches %d Deployments, want 1", objectDescription(s), selector, matched)
		}
	}
}

func TestHelmPodDisruptionBudgets(t *testing.T) {
	t.Parallel()
	check := func(name string, objects []renderedObject, components ...string) {
		t.Helper()
		budgets := objectsOfKind(objects, "PodDisruptionBudget")
		if len(budgets) != len(components) {
			t.Errorf("%s: got %d PodDisruptionBudgets, want %d", name, len(budgets), len(components))
		}
		for _, component := range components {
			pdb := mustFindObject(t, objects, "PodDisruptionBudget", component)
			if got := asString(dig(pdb, "spec", "maxUnavailable")); got != "1" {
				t.Errorf("%s: %s maxUnavailable = %q, want 1", name, objectName(pdb), got)
			}
			selector := stringMap(dig(pdb, "spec", "selector", "matchLabels"))
			for _, d := range objectsOfKind(objects, "Deployment") {
				matches := isSubset(selector, podLabels(d))
				if want := objectComponent(d) == component; matches != want {
					t.Errorf("%s: %s selector %v matches %s = %v, want %v", name, objectName(pdb), selector, objectName(d), matches, want)
				}
			}
		}
	}
	check("minimal", renderChart(t, []string{helmMinimalFile}), "orchestrator", "runner")
	check("orchestrator disabled", renderChart(t, []string{helmMinimalFile}, "orchestrator.podDisruptionBudget.enabled=false"), "runner")
}

func TestHelmMigrationJob(t *testing.T) {
	t.Parallel()
	objects := renderChart(t, []string{helmMinimalFile})
	requireBaseObjects(t, objects)
	jobs := objectsOfKind(objects, "Job")
	if len(jobs) != 1 {
		t.Fatalf("got %d Jobs, want 1", len(jobs))
	}
	job := mustFindObject(t, objects, "Job", "migrate")
	annotations := stringMap(dig(job, "metadata", "annotations"))
	if got := annotations["helm.sh/hook"]; got != "pre-install,pre-upgrade" {
		t.Errorf("helm.sh/hook = %q, want pre-install,pre-upgrade", got)
	}
	if got := annotations["helm.sh/hook-delete-policy"]; !strings.Contains(got, "before-hook-creation") {
		t.Errorf("helm.sh/hook-delete-policy = %q, want it to contain before-hook-creation", got)
	}
	if got := asString(dig(job, "spec", "template", "spec", "restartPolicy")); got != "Never" {
		t.Errorf("restartPolicy = %q, want Never", got)
	}
	args := asList(mainContainer(t, job)["args"])
	if len(args) != 1 || asString(args[0]) != "migrate" {
		t.Errorf("migrate args = %v, want [migrate]", args)
	}
	if sa := asString(dig(job, "spec", "template", "spec", "serviceAccountName")); sa != "" {
		t.Errorf("migrate Job serviceAccountName = %q without migrate.serviceAccountName, want none", sa)
	}
	orchestrator := mainContainer(t, mustFindObject(t, objects, "Deployment", "orchestrator"))
	if got := envOf(orchestrator)["YUMDRAKE_MIGRATE_ON_START"].Value; got != "false" {
		t.Errorf("orchestrator YUMDRAKE_MIGRATE_ON_START = %q, want false", got)
	}

	disabled := renderChart(t, []string{helmMinimalFile}, "migrate.enabled=false")
	if jobs := objectsOfKind(disabled, "Job"); len(jobs) != 0 {
		t.Errorf("migrate.enabled=false still renders %d Jobs", len(jobs))
	}

	full := renderChart(t, []string{helmFullFile})
	fullJob := mustFindObject(t, full, "Job", "migrate")
	if sa := asString(dig(fullJob, "spec", "template", "spec", "serviceAccountName")); sa != "yumdrake-migrate" {
		t.Errorf("full: migrate Job serviceAccountName = %q, want yumdrake-migrate", sa)
	}
}

func TestHelmServiceAccounts(t *testing.T) {
	t.Parallel()
	const roleAnnotation = "eks.amazonaws.com/role-arn"
	roleArns := map[string]string{
		"orchestrator": "arn:aws:iam::123456789012:role/yumdrake-orchestrator",
		"runner":       "arn:aws:iam::123456789012:role/yumdrake-runner",
		"assistant":    "arn:aws:iam::123456789012:role/yumdrake-assistant",
	}
	full := renderChart(t, []string{helmFullFile})
	requireBaseObjects(t, full)
	if got := len(objectsOfKind(full, "ServiceAccount")); got != 3 {
		t.Errorf("full: got %d ServiceAccounts, want 3", got)
	}
	for component, roleArn := range roleArns {
		sa := mustFindObject(t, full, "ServiceAccount", component)
		if got := stringMap(dig(sa, "metadata", "annotations"))[roleAnnotation]; got != roleArn {
			t.Errorf("full: %s ServiceAccount %s = %q, want %q", component, roleAnnotation, got, roleArn)
		}
		if dig(sa, "automountServiceAccountToken") != false {
			t.Errorf("full: %s ServiceAccount automountServiceAccountToken = %v, want false", component, dig(sa, "automountServiceAccountToken"))
		}
		deployment := mustFindObject(t, full, "Deployment", component)
		if got := asString(dig(deployment, "spec", "template", "spec", "serviceAccountName")); got != objectName(sa) {
			t.Errorf("full: %s Deployment uses ServiceAccount %q, want %q", component, got, objectName(sa))
		}
	}

	minimal := renderChart(t, []string{helmMinimalFile})
	if got := len(objectsOfKind(minimal, "ServiceAccount")); got != 2 {
		t.Errorf("minimal: got %d ServiceAccounts, want 2", got)
	}
	for _, sa := range objectsOfKind(minimal, "ServiceAccount") {
		if _, ok := stringMap(dig(sa, "metadata", "annotations"))[roleAnnotation]; ok {
			t.Errorf("minimal: %s has a %s annotation without a roleArn", objectName(sa), roleAnnotation)
		}
	}

	existing := renderChart(t, []string{helmMinimalFile}, "runner.serviceAccount.create=false", "runner.serviceAccount.name=existing")
	if findObject(existing, "ServiceAccount", helmNamePrefix+"runner") != nil {
		t.Errorf("runner.serviceAccount.create=false still renders the runner ServiceAccount")
	}
	if got := len(objectsOfKind(existing, "ServiceAccount")); got != 1 {
		t.Errorf("runner.serviceAccount.create=false: got %d ServiceAccounts, want 1", got)
	}
	runner := mustFindObject(t, existing, "Deployment", "runner")
	if got := asString(dig(runner, "spec", "template", "spec", "serviceAccountName")); got != "existing" {
		t.Errorf("runner uses ServiceAccount %q, want existing", got)
	}
}

func TestHelmAssistantIsOptional(t *testing.T) {
	t.Parallel()
	minimal := renderChart(t, []string{helmMinimalFile})
	requireBaseObjects(t, minimal)
	if findObject(minimal, "Deployment", helmNamePrefix+"assistant") != nil {
		t.Errorf("minimal renders the assistant Deployment")
	}
	if findObject(minimal, "Service", helmNamePrefix+"assistant") != nil {
		t.Errorf("minimal renders the assistant Service")
	}
	orchestrator := mainContainer(t, mustFindObject(t, minimal, "Deployment", "orchestrator"))
	if _, ok := envOf(orchestrator)["YUMDRAKE_ASSISTANT_URL"]; ok {
		t.Errorf("minimal: orchestrator has YUMDRAKE_ASSISTANT_URL")
	}

	full := renderChart(t, []string{helmFullFile})
	assistant := mustFindObject(t, full, "Deployment", "assistant")
	mustFindObject(t, full, "Service", "assistant")
	fullOrchestrator := mainContainer(t, mustFindObject(t, full, "Deployment", "orchestrator"))
	wantAssistantURL := "http://yd-yumdrake-assistant.yumdrake-test.svc:8090"
	if got := envOf(fullOrchestrator)["YUMDRAKE_ASSISTANT_URL"].Value; got != wantAssistantURL {
		t.Errorf("orchestrator YUMDRAKE_ASSISTANT_URL = %q, want %q", got, wantAssistantURL)
	}
	wantOrchestratorURL := "http://yd-yumdrake-orchestrator.yumdrake-test.svc:80"
	if got := envOf(mainContainer(t, assistant))["YUMDRAKE_ORCHESTRATOR_URL"].Value; got != wantOrchestratorURL {
		t.Errorf("assistant YUMDRAKE_ORCHESTRATOR_URL = %q, want %q", got, wantOrchestratorURL)
	}
}

func TestHelmPodsRunAsNonRootReadOnly(t *testing.T) {
	t.Parallel()
	for _, file := range valuesFiles() {
		objects := renderChart(t, []string{file})
		requireBaseObjects(t, objects)
		for _, o := range objects {
			if !isPodWorkload(o) {
				continue
			}
			spec := podSpec(o)
			if dig(spec, "securityContext", "runAsNonRoot") != true {
				t.Errorf("%s: %s pod does not set runAsNonRoot: true", file, objectDescription(o))
			}
			if dig(spec, "automountServiceAccountToken") != false {
				t.Errorf("%s: %s pod does not set automountServiceAccountToken: false", file, objectDescription(o))
			}
			for _, c := range containersOf(o) {
				what := fmt.Sprintf("%s: %s container %s", file, objectDescription(o), asString(c["name"]))
				if dig(c, "securityContext", "readOnlyRootFilesystem") != true {
					t.Errorf("%s does not set readOnlyRootFilesystem: true", what)
				}
				if dig(c, "securityContext", "allowPrivilegeEscalation") != false {
					t.Errorf("%s does not set allowPrivilegeEscalation: false", what)
				}
				dropsAll := false
				for _, capability := range asList(dig(c, "securityContext", "capabilities", "drop")) {
					if asString(capability) == "ALL" {
						dropsAll = true
					}
				}
				if !dropsAll {
					t.Errorf("%s does not drop ALL capabilities", what)
				}
			}
		}
	}
}

func TestHelmEveryContainerHasWritableTmp(t *testing.T) {
	t.Parallel()
	for _, file := range valuesFiles() {
		objects := renderChart(t, []string{file})
		requireBaseObjects(t, objects)
		for _, o := range objects {
			if !isPodWorkload(o) {
				continue
			}
			emptyDirs := map[string]bool{}
			for _, v := range asList(dig(podSpec(o), "volumes")) {
				if dig(v, "emptyDir") != nil {
					emptyDirs[asString(dig(v, "name"))] = true
				}
			}
			for _, c := range containersOf(o) {
				writable := false
				for _, m := range asList(c["volumeMounts"]) {
					if asString(dig(m, "mountPath")) == "/tmp" && emptyDirs[asString(dig(m, "name"))] {
						writable = true
					}
				}
				if !writable {
					t.Errorf("%s: %s container %s does not mount /tmp from an emptyDir volume of its pod",
						file, objectDescription(o), asString(c["name"]))
				}
			}
		}
	}
}

func TestHelmPodsUseImagePullSecrets(t *testing.T) {
	t.Parallel()
	objects := renderChart(t, []string{helmFullFile})
	requireBaseObjects(t, objects)
	checked := 0
	for _, o := range objects {
		if !isPodWorkload(o) {
			continue
		}
		checked++
		found := false
		for _, s := range asList(dig(podSpec(o), "imagePullSecrets")) {
			if asString(dig(s, "name")) == "registry-pull" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s pod spec has no imagePullSecrets entry registry-pull", objectDescription(o))
		}
	}
	if checked == 0 {
		t.Fatal("no pod workloads rendered")
	}
}

func TestHelmRunnerArtifactStore(t *testing.T) {
	t.Parallel()
	const artifactDir = "/var/lib/yumdrake/artifacts"

	bucket := renderChart(t, []string{helmMinimalFile})
	requireBaseObjects(t, bucket)
	env := envOf(mainContainer(t, mustFindObject(t, bucket, "Deployment", "runner")))
	if got := env["YUMDRAKE_ARTIFACT_BUCKET"].Value; got != "yumdrake-config-copies" {
		t.Errorf("bucket store: YUMDRAKE_ARTIFACT_BUCKET = %q, want yumdrake-config-copies", got)
	}
	if _, ok := env["YUMDRAKE_ARTIFACT_DIR"]; ok {
		t.Errorf("bucket store: YUMDRAKE_ARTIFACT_DIR is set")
	}

	local := renderChart(t, []string{helmMinimalFile}, "runner.artifacts.store=emptyDir")
	runner := mustFindObject(t, local, "Deployment", "runner")
	container := mainContainer(t, runner)
	env = envOf(container)
	if got := env["YUMDRAKE_ARTIFACT_DIR"].Value; got != artifactDir {
		t.Errorf("emptyDir store: YUMDRAKE_ARTIFACT_DIR = %q, want %q", got, artifactDir)
	}
	if _, ok := env["YUMDRAKE_ARTIFACT_BUCKET"]; ok {
		t.Errorf("emptyDir store: YUMDRAKE_ARTIFACT_BUCKET is set")
	}
	volumeName := ""
	for _, m := range asList(container["volumeMounts"]) {
		if asString(dig(m, "mountPath")) == artifactDir {
			volumeName = asString(dig(m, "name"))
		}
	}
	if volumeName == "" {
		t.Fatalf("emptyDir store: nothing is mounted at %s", artifactDir)
	}
	backedByEmptyDir := false
	for _, v := range asList(dig(runner, "spec", "template", "spec", "volumes")) {
		if asString(dig(v, "name")) == volumeName && asMap(dig(v, "emptyDir")) != nil {
			backedByEmptyDir = true
		}
	}
	if !backedByEmptyDir {
		t.Errorf("emptyDir store: volume %q mounted at %s is not an emptyDir", volumeName, artifactDir)
	}
}
