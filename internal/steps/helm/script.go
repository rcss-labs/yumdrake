package helm

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

var (
	clusterPattern   = regexp.MustCompile(`^[0-9A-Za-z][A-Za-z0-9_-]{0,99}$`)
	regionPattern    = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)
	namespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	releasePattern   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,51}[a-z0-9])?$`)
	toolVersion      = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	chartVersion     = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]*)?$`)
	ociChartPattern  = regexp.MustCompile(`^oci://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._-]+)+$`)
	chartNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)
	ociURLPattern    = regexp.MustCompile(`^oci://([A-Za-z0-9.-]+(:[0-9]+)?)(/[A-Za-z0-9._/-]*)?$`)
	setKeyPattern    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.\-\[\]]{0,252}$`)
	ecrHostPattern   = regexp.MustCompile(`^[0-9]+\.dkr\.ecr\.([a-z0-9-]+)\.amazonaws\.com(\.cn)?$`)
)

// checked is a ScriptInput after validation, with each value already quoted.
type checked struct {
	in    ScriptInput
	helm4 bool
	// pullsChart says the script gets the chart (helm-diff and helm-upgrade).
	pullsChart bool
	// flags are the -f and --set arguments, ready to be appended to a command.
	flags string
	out   string // the Out path, quoted
	// outDir is the folder of Out, quoted; "" when Out is at the workspace root.
	outDir      string
	chartSource string // the local chart folder, quoted
	// loginHost is the registry host of an oci login; "" without one.
	loginHost string
	// ecrHost and ecrRegion are set for an ECR chart without Login.
	ecrHost, ecrRegion string
	timeoutSeconds     int
}

// check validates the input. needChart says the script gets the chart.
func (in ScriptInput) check(needChart bool) (checked, error) {
	c := checked{in: in, pullsChart: needChart}
	for _, f := range []struct {
		name, value string
		pattern     *regexp.Regexp
	}{
		{"Cluster", in.Cluster, clusterPattern}, {"Region", in.Region, regionPattern},
		{"Namespace", in.Namespace, namespacePattern}, {"Release", in.Release, releasePattern},
		{"HelmVersion", in.HelmVersion, toolVersion}, {"DiffVersion", in.DiffVersion, toolVersion},
	} {
		if !f.pattern.MatchString(f.value) {
			return checked{}, fmt.Errorf("helm: %s is not usable", f.name)
		}
	}
	c.helm4 = !strings.HasPrefix(in.HelmVersion, "3.")
	if err := spec.ValidWorkspacePath(in.Out); err != nil {
		return checked{}, fmt.Errorf("helm: Out %q: %w", in.Out, err)
	}
	c.out = rel(in.Out)
	if dir := path.Dir(in.Out); dir != "." {
		c.outDir = rel(dir)
	}
	c.timeoutSeconds = int((in.HelmTimeout + time.Second - 1) / time.Second)
	if !needChart {
		return c, nil
	}
	if err := c.checkChart(); err != nil {
		return checked{}, err
	}
	return c, nil
}

func (c *checked) checkChart() error {
	in := c.in
	switch in.ChartKind {
	case spec.HelmChartOCI:
		if !ociChartPattern.MatchString(in.Chart) {
			return errors.New("helm: Chart is not an oci:// chart reference")
		}
	case spec.HelmChartRepo:
		if !chartNamePattern.MatchString(in.Chart) {
			return errors.New("helm: Chart is not a chart name")
		}
		if spec.HelmRepoURLProblem(in.Repo) != "" {
			return errors.New("helm: Repo is not an https:// URL")
		}
	case spec.HelmChartLocal:
		if err := spec.ValidWorkspacePath(in.From); err != nil {
			return fmt.Errorf("helm: From %q: %w", in.From, err)
		}
		if err := spec.ValidWorkspacePath(in.Chart); err != nil {
			return fmt.Errorf("helm: Chart %q: %w", in.Chart, err)
		}
		c.chartSource = rel(path.Join(in.From, in.Chart))
	default:
		return errors.New("helm: ChartKind is not oci, repo or local")
	}
	if in.ChartKind != spec.HelmChartLocal && !chartVersion.MatchString(in.Version) {
		return errors.New("helm: Version is not an exact chart version")
	}
	var b strings.Builder
	if len(in.Values) > 0 {
		if err := spec.ValidWorkspacePath(in.From); err != nil {
			return fmt.Errorf("helm: values need From: %w", err)
		}
	}
	for _, v := range in.Values {
		if err := spec.ValidWorkspacePath(v); err != nil {
			return fmt.Errorf("helm: values file %q: %w", v, err)
		}
		b.WriteString(" -f " + rel(path.Join(in.From, v)))
	}
	keys := make([]string, 0, len(in.Set))
	for k := range in.Set {
		if !setKeyPattern.MatchString(k) {
			return errors.New("helm: a set key is not usable")
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(" --set " + quote(k+"="+escapeSet(in.Set[k])))
	}
	c.flags = b.String()
	return c.checkLogin()
}

// checkLogin works out the registry login of an oci or repository chart.
func (c *checked) checkLogin() error {
	in := c.in
	switch {
	case in.Login && in.ChartKind == spec.HelmChartRepo:
		if in.RepositoryURL != in.Repo && spec.HelmRepoURLProblem(in.RepositoryURL) != "" {
			return errors.New("helm: RepositoryURL is not an https:// URL")
		}
	case in.Login && in.ChartKind == spec.HelmChartOCI:
		m := ociURLPattern.FindStringSubmatch(in.RepositoryURL)
		if m == nil {
			return errors.New("helm: RepositoryURL is not an oci:// URL")
		}
		c.loginHost = m[1]
	case in.Login && in.ChartKind == spec.HelmChartLocal:
		// A local chart pulls nothing, so there is nothing to log in to.
		c.in.Login = false
	case !in.Login && in.ChartKind == spec.HelmChartOCI:
		host := strings.SplitN(strings.TrimPrefix(in.Chart, "oci://"), "/", 2)[0]
		if m := ecrHostPattern.FindStringSubmatch(host); m != nil {
			c.ecrHost, c.ecrRegion = host, m[1]
		}
	}
	return nil
}

// escapeSet escapes a --set value: Helm reads "," as a separator and "\" as the escape.
func escapeSet(v string) string {
	return strings.NewReplacer(`\`, `\\`, `,`, `\,`).Replace(v)
}

// quote returns s as one single-quoted shell word.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// rel returns the workspace path as one quoted word that starts with "./", so
// a path that begins with a dash is never read as an option.
func rel(p string) string { return quote("./" + p) }

type scriptBuilder struct{ strings.Builder }

func (b *scriptBuilder) line(format string, args ...any) {
	_, _ = fmt.Fprintf(b, format, args...)
	_ = b.WriteByte('\n')
}

func (b *scriptBuilder) raw(s string) { _, _ = b.WriteString(s) }

// newScriptBuilder starts a script with the parts every task shares: the tool
// and version checks, a private temporary folder that is removed on every
// exit, Helm's folders under it, the kubeconfig and the login. It prints
// nothing of what Helm prints; only fixed words and Helm's "Error:" lines.
func newScriptBuilder(c checked) *scriptBuilder {
	b := &scriptBuilder{}
	b.raw(`# Generated by Yumdrake. Runs under sh -e in the workspace root; transfers are done by the caller.
umask 077
yd_fail() { printf '%s\n' "$2" >&2; exit "$1"; }
for yd_tool in helm aws sha256sum awk sed grep cat tr rm mkdir mktemp; do
  command -v "$yd_tool" >/dev/null 2>&1 || yd_fail ` + fmt.Sprint(ExitMissingTool) + ` "the image has no $yd_tool"
done
`)
	b.line(`yd_hv=$(helm version --template '{{.Version}}' 2>/dev/null) || yd_hv=`)
	b.line(`[ "$yd_hv" = %s ] || yd_fail %d %s`, quote("v"+c.in.HelmVersion), ExitVersion, quote("helm is not version "+c.in.HelmVersion))
	b.line(`yd_dv=$(helm plugin list 2>/dev/null | awk '$1 == "diff" { print $2; exit }') || yd_dv=`)
	b.line(`[ "${yd_dv#v}" = %s ] || yd_fail %d %s`, quote(c.in.DiffVersion), ExitVersion, quote("the helm-diff plugin is not version "+c.in.DiffVersion))
	b.line(`yd_base=${TMPDIR:-/tmp}; case $yd_base in /*) ;; *) yd_base=/tmp ;; esac`)
	b.line(`yd_tmp=$(mktemp -d "$yd_base/yd-helm.XXXXXX") || yd_fail %d 'could not make a temporary folder'`, ExitMissingTool)
	b.line(`trap 'rm -rf "$yd_tmp"' EXIT`)
	b.line(`trap 'exit 1' HUP INT TERM`)
	// The plugins folder is read before Helm's data folder moves, so helm-diff stays found.
	b.line(`yd_plugins=$(helm env HELM_PLUGINS 2>/dev/null) || yd_plugins=`)
	b.line(`[ -z "$yd_plugins" ] || { HELM_PLUGINS=$yd_plugins; export HELM_PLUGINS; }`)
	b.line(`HELM_CACHE_HOME="$yd_tmp/helm/cache"; HELM_CONFIG_HOME="$yd_tmp/helm/config"; HELM_DATA_HOME="$yd_tmp/helm/data"`)
	b.line(`HELM_REGISTRY_CONFIG="$yd_tmp/helm/config/registry.json"; HELM_REPOSITORY_CONFIG="$yd_tmp/helm/config/repositories.yaml"; HELM_REPOSITORY_CACHE="$yd_tmp/helm/cache/repository"`)
	b.line(`export HELM_CACHE_HOME HELM_CONFIG_HOME HELM_DATA_HOME HELM_REGISTRY_CONFIG HELM_REPOSITORY_CONFIG HELM_REPOSITORY_CACHE`)
	b.line(`mkdir -p "$yd_tmp/helm/cache" "$yd_tmp/helm/config" "$yd_tmp/helm/data" || yd_fail %d 'could not make a temporary folder'`, ExitMissingTool)
	b.line(`HELM_NO_COLOR=1; export HELM_NO_COLOR`)
	// Only Helm's own "Error:" lines are ever printed, never its other output,
	// and never a value in them: Kubernetes validation errors quote the value
	// they refuse, so each "..." span and the text after "Invalid value:" go.
	b.raw(`yd_errs() { [ -f "$yd_tmp/err" ] && awk '
function redact(s,  i) {
  gsub(/"[^"]*"/, "\001", s)
  i = index(s, "\"")
  if (i) s = substr(s, 1, i - 1) "\001"
  sub(/Invalid value:.*/, "Invalid value: \002", s)
  gsub(/\001/, "\"***\"", s); gsub(/\002/, "***", s)
  return s
}
/^Error:/ && n < 5 { print substr(redact($0), 1, 300); n++ }' "$yd_tmp/err" >&2 || true; }
`)
	b.line(`KUBECONFIG="$yd_tmp/kubeconfig"; export KUBECONFIG`)
	b.line(`aws eks update-kubeconfig --name %s --region %s --kubeconfig "$yd_tmp/kubeconfig" >/dev/null 2>"$yd_tmp/err" || { yd_errs; yd_fail %d %s; }`,
		quote(c.in.Cluster), quote(c.in.Region), ExitCluster, quote("could not reach the cluster "+c.in.Cluster+": check the task role's EKS access entry"))
	b.login(c)
	return b
}

// login logs in to the repository or registry, then drops the credentials
// from the environment. The password only travels on helm's standard input.
func (b *scriptBuilder) login(c checked) {
	failed := fmt.Sprintf(`{ yd_errs; yd_fail %d 'the login to the repository failed'; }`, ExitLogin)
	switch {
	case c.in.Login:
		b.line(`[ -n "${%s:-}" ] && [ -n "${%s:-}" ] || yd_fail %d 'the repository credentials are missing'`, UsernameVar, PasswordVar, ExitLogin)
		if c.in.ChartKind == "repo" {
			b.line(`printf '%%s' "$%s" | helm repo add yd-repo %s --username "$%s" --password-stdin >/dev/null 2>"$yd_tmp/err" || %s`,
				PasswordVar, quote(c.in.RepositoryURL), UsernameVar, failed)
		} else {
			b.line(`printf '%%s' "$%s" | helm registry login %s --username "$%s" --password-stdin >/dev/null 2>"$yd_tmp/err" || %s`,
				PasswordVar, quote(c.loginHost), UsernameVar, failed)
		}
	case c.ecrHost != "":
		b.line(`yd_pw=$(aws ecr get-login-password --region %s 2>"$yd_tmp/err") || { yd_errs; yd_fail %d 'could not get an ECR login'; }`, quote(c.ecrRegion), ExitLogin)
		b.line(`printf '%%s' "$yd_pw" | helm registry login %s --username AWS --password-stdin >/dev/null 2>"$yd_tmp/err" || %s`, quote(c.ecrHost), failed)
		b.line(`unset yd_pw`)
	}
	b.line(`unset %s %s`, UsernameVar, PasswordVar)
}

// getChart pulls or packages the chart into yd_chart and, for oci and repo
// charts, puts the SHA-256 of the archive in yd_digest.
func (b *scriptBuilder) getChart(c checked) {
	in := c.in
	b.line(`mkdir "$yd_tmp/chart" || yd_fail %d 'could not make a temporary folder'`, ExitChart)
	switch {
	case in.ChartKind == spec.HelmChartOCI:
		b.line(`yd_get() { helm pull %s --version %s -d "$yd_tmp/chart"; }`, quote(in.Chart), quote(in.Version))
	case in.ChartKind == spec.HelmChartRepo && in.Login:
		b.line(`yd_get() { helm pull %s --version %s -d "$yd_tmp/chart"; }`, quote("yd-repo/"+in.Chart), quote(in.Version))
	case in.ChartKind == spec.HelmChartRepo:
		b.line(`yd_get() { helm pull %s --repo %s --version %s -d "$yd_tmp/chart"; }`, quote(in.Chart), quote(in.Repo), quote(in.Version))
	default:
		b.line(`yd_get() { helm package %s -d "$yd_tmp/chart"; }`, c.chartSource)
	}
	b.line(`yd_get >/dev/null 2>"$yd_tmp/err" || { yd_errs; yd_fail %d 'the chart could not be pulled or packaged'; }`, ExitChart)
	b.raw(`yd_chart=; yd_n=0
for yd_f in "$yd_tmp"/chart/*.tgz; do
  [ -f "$yd_f" ] || continue
  yd_chart=$yd_f; yd_n=$((yd_n + 1))
done
`)
	b.line(`[ "$yd_n" -eq 1 ] || yd_fail %d 'the chart archive is missing'`, ExitChart)
	b.line(`yd_digest=`)
	if in.ChartKind != spec.HelmChartLocal {
		b.line(`yd_digest=$(sha256sum "$yd_chart" | awk '{ print $1 }') || yd_digest=`)
		b.line(`case $yd_digest in *[!0-9a-f]*) yd_digest= ;; esac`)
		b.line(`[ "${#yd_digest}" -eq 64 ] || yd_fail %d 'could not take the digest of the chart'`, ExitChart)
		b.line(`yd_digest=sha256:$yd_digest`)
	}
}

// history defines yd_history, which sets yd_cur to the release's current
// revision (0: not installed) and leaves every revision in $yd_tmp/revs.
func (b *scriptBuilder) history(c checked) { b.historyExiting(c, ExitCluster, "") }

// historyAfterChange reads the revision after a change that succeeded: a
// failure exits ExitRevisionUnread, so the leg says the change was made.
func (b *scriptBuilder) historyAfterChange(c checked) {
	b.historyExiting(c, ExitRevisionUnread, "the change was made, but ")
}

func (b *scriptBuilder) historyExiting(c checked, exit int, prefix string) {
	b.line(`yd_history() {`)
	b.line(`  if helm history %s -n %s -o json > "$yd_tmp/hist" 2> "$yd_tmp/err"; then`, quote(c.in.Release), quote(c.in.Namespace))
	b.raw(`    grep -o '"revision":[0-9]*' "$yd_tmp/hist" | sed 's/.*://' > "$yd_tmp/revs" || : > "$yd_tmp/revs"
    yd_cur=$(awk '$1 + 0 > m { m = $1 + 0 } END { print m + 0 }' "$yd_tmp/revs") || yd_cur=
  elif grep -q 'release: not found' "$yd_tmp/err"; then
    : > "$yd_tmp/revs"; yd_cur=0
  else
`)
	b.line(`    yd_errs; yd_fail %d %s`, exit, quote(prefix+"helm could not read the release history: the cluster did not answer"))
	b.line(`  fi`)
	b.line(`  case $yd_cur in ''|*[!0-9]*) yd_fail %d %s ;; esac`, exit, quote(prefix+"could not read the release revision"))
	b.line(`}`)
	b.line(`yd_history`)
}

// diffFns defines yd_diff (helm diff upgrade of the pulled chart) and
// yd_render, which sets yd_render_hash to the SHA-256 of the full diff with
// secrets shown. The diff text goes straight into sha256sum: never into a
// file, a variable or the log.
func (b *scriptBuilder) diffFns(c checked) {
	b.line(`yd_diff() { helm diff upgrade %s "$yd_chart" -n %s --allow-unreleased%s "$@"; }`, quote(c.in.Release), quote(c.in.Namespace), c.flags)
	b.line(`yd_render() {`)
	b.line(`  { yd_diff --output diff --show-secrets --no-color 2> "$yd_tmp/err" && echo 0 > "$yd_tmp/rc" || echo $? > "$yd_tmp/rc"; } | sha256sum | awk '{ print $1 }' > "$yd_tmp/render"`)
	b.line(`  [ "$(cat "$yd_tmp/rc")" = 0 ] || { yd_errs; yd_fail %d 'helm diff failed'; }`, ExitDiff)
	b.line(`  yd_render_hash=$(cat "$yd_tmp/render")`)
	b.line(`  case $yd_render_hash in *[!0-9a-f]*) yd_render_hash= ;; esac`)
	b.line(`  [ "${#yd_render_hash}" -eq 64 ] || yd_fail %d 'could not hash the diff'`, ExitDiff)
	b.line(`}`)
	b.line(`yd_render`)
}

// startInspectFolder makes an empty folder at Out, where the inspect task keeps its files.
func (b *scriptBuilder) startInspectFolder(c checked) {
	b.line(`rm -rf %s; mkdir -p %s || yd_fail %d 'could not make the inspect folder'`, c.out, c.out, ExitDiff)
}

// keepInspect writes the report in $yd_tmp/changes.json (an empty report as
// []) and the meta lines to Out.
func (b *scriptBuilder) keepInspect(c checked, meta string, args string) {
	b.line(`[ -s "$yd_tmp/changes.json" ] || echo '[]' > "$yd_tmp/changes.json"`)
	b.startInspectFolder(c)
	b.line(`cat "$yd_tmp/changes.json" > %s/%s || yd_fail %d 'could not keep the changes'`, c.out, ChangesFile, ExitDiff)
	b.line(`printf %s %s > %s/%s || yd_fail %d 'could not keep the meta file'`, quote(meta), args, c.out, MetaFile, ExitDiff)
}

// keepResult writes the result file: the release's revision after the change.
func (b *scriptBuilder) keepResult(c checked, revision string) {
	if c.outDir != "" {
		b.line(`mkdir -p %s || yd_fail %d 'the change was made, but the result folder could not be made'`, c.outDir, ExitRevisionUnread)
	}
	b.line(`printf 'revision=%%s\n' %s > %s || yd_fail %d 'the change was made, but the result could not be kept'`, revision, c.out, ExitRevisionUnread)
}

// requireRevision refuses to go on unless the release is at the revision the inspect task saw.
func (b *scriptBuilder) requireRevision(revision int) {
	b.line(`[ "$yd_cur" = %d ] || yd_fail %d "the release moved to revision $yd_cur since the inspect task (it was at revision %d); nothing was changed"`, revision, ExitStale, revision)
}

// timeoutFlags is what the act task's helm command takes for waiting and the timeout.
func (c checked) timeoutFlags() string { return fmt.Sprintf("--wait --timeout %ds", c.timeoutSeconds) }

// DiffScript is the inspect task of helm-diff and helm-upgrade: it pulls the
// chart, keeps helm-diff's JSON report and, in the meta file, the release's
// revision, the chart's digest and the SHA-256 of the full diff.
func DiffScript(in ScriptInput) (string, error) {
	c, err := in.check(true)
	if err != nil {
		return "", err
	}
	b := newScriptBuilder(c)
	b.getChart(c)
	b.history(c)
	b.diffFns(c)
	b.line(`yd_diff --output json > "$yd_tmp/changes.json" 2> "$yd_tmp/err" || { yd_errs; yd_fail %d 'helm diff failed'; }`, ExitDiff)
	if in.ChartKind == spec.HelmChartLocal {
		b.keepInspect(c, "revision=%s\nrender=%s\n", `"$yd_cur" "$yd_render_hash"`)
	} else {
		b.keepInspect(c, "revision=%s\nchart_digest=%s\nrender=%s\n", `"$yd_cur" "$yd_digest" "$yd_render_hash"`)
	}
	return b.String(), nil
}

// UpgradeScript is helm-upgrade's act task; it refuses to change anything
// unless the chart digest, the release revision and the render hash are still m's.
func UpgradeScript(in ScriptInput, m Meta) (string, error) {
	c, err := in.check(true)
	if err != nil {
		return "", err
	}
	if in.HelmTimeout < time.Second {
		return "", errors.New("helm: HelmTimeout must be at least a second")
	}
	if !renderPattern.MatchString(m.Render) {
		return "", errors.New("helm: Meta.Render is not the inspected hash")
	}
	if in.ChartKind != spec.HelmChartLocal && !digestPattern.MatchString(m.ChartDigest) {
		return "", errors.New("helm: Meta.ChartDigest is not the inspected digest")
	}
	b := newScriptBuilder(c)
	b.getChart(c)
	if in.ChartKind != spec.HelmChartLocal {
		b.line(`[ "$yd_digest" = %s ] || yd_fail %d 'the chart changed since the diff (its digest is not the inspected one); nothing was changed'`, quote(m.ChartDigest), ExitStale)
	}
	b.history(c)
	b.requireRevision(m.Revision)
	b.diffFns(c)
	b.line(`[ "$yd_render_hash" = %s ] || yd_fail %d 'the rendered manifests changed since the diff (values, chart or cluster); nothing was changed'`, quote(m.Render), ExitStale)
	atomic := "--atomic"
	if c.helm4 {
		atomic = "--rollback-on-failure"
	}
	b.line(`helm upgrade --install %s "$yd_chart" -n %s --wait %s --timeout %ds%s > /dev/null 2> "$yd_tmp/err" || { yd_errs; yd_fail %d 'helm upgrade failed'; }`,
		quote(in.Release), quote(in.Namespace), atomic, c.timeoutSeconds, c.flags, ExitHelmFailed)
	b.historyAfterChange(c)
	b.line(`[ "$yd_cur" -gt 0 ] || yd_fail %d 'the change was made, but the release is not there after the upgrade'`, ExitRevisionUnread)
	b.keepResult(c, `"$yd_cur"`)
	return b.String(), nil
}

// releaseOnly checks an input that has no chart: rollback and uninstall.
func releaseOnly(in ScriptInput) (checked, error) { return in.check(false) }

// RollbackInspectScript is helm-rollback's inspect task: it resolves the
// target revision, which must be in the release's history, and keeps helm-diff's
// report of the rollback.
func RollbackInspectScript(in ScriptInput) (string, error) {
	c, err := releaseOnly(in)
	if err != nil {
		return "", err
	}
	if in.Revision < 0 {
		return "", errors.New("helm: Revision is negative")
	}
	b := newScriptBuilder(c)
	b.history(c)
	b.line(`[ "$yd_cur" -gt 0 ] || yd_fail %d 'the release is not installed: there is nothing to roll back'`, ExitNotFound)
	if in.Revision > 0 {
		b.line(`yd_target=%d`, in.Revision)
	} else {
		b.line(`yd_target=$((yd_cur - 1))`)
	}
	b.line(`[ "$yd_target" -ge 1 ] || yd_fail %d 'the release has no earlier revision to roll back to'`, ExitNotFound)
	b.line(`grep -qx "$yd_target" "$yd_tmp/revs" || yd_fail %d "the release has no revision $yd_target"`, ExitNotFound)
	b.line(`helm diff rollback %s "$yd_target" -n %s --output json > "$yd_tmp/changes.json" 2> "$yd_tmp/err" || { yd_errs; yd_fail %d 'helm diff failed'; }`,
		quote(in.Release), quote(in.Namespace), ExitDiff)
	b.keepInspect(c, "revision=%s\ntarget=%s\n", `"$yd_cur" "$yd_target"`)
	return b.String(), nil
}

// RollbackScript is helm-rollback's act task; it refuses unless the release is still at m.Revision.
func RollbackScript(in ScriptInput, m Meta) (string, error) {
	c, err := releaseOnly(in)
	if err != nil {
		return "", err
	}
	if in.HelmTimeout < time.Second {
		return "", errors.New("helm: HelmTimeout must be at least a second")
	}
	if m.Revision < 1 || m.Target < 1 {
		return "", errors.New("helm: Meta needs the release's revision and a rollback target")
	}
	b := newScriptBuilder(c)
	b.history(c)
	b.requireRevision(m.Revision)
	b.line(`grep -qx %d "$yd_tmp/revs" || yd_fail %d 'the target revision is no longer in the release history'`, m.Target, ExitNotFound)
	b.line(`helm rollback %s %d -n %s %s > /dev/null 2> "$yd_tmp/err" || { yd_errs; yd_fail %d 'helm rollback failed'; }`,
		quote(in.Release), m.Target, quote(in.Namespace), c.timeoutFlags(), ExitHelmFailed)
	b.historyAfterChange(c)
	b.keepResult(c, `"$yd_cur"`)
	return b.String(), nil
}

// manifestAwk turns `helm get manifest` into helm-diff-shaped JSON with change
// REMOVE for each document's top-level kind and metadata name and namespace.
// A value that is not a plain name is dropped, and the manifest is not kept.
const manifestAwk = `function clean(v, q) {
  sub(/^[^:]*:/, "", v); sub(/[ \t\r]+#.*$/, "", v); sub(/^[ \t]+/, "", v); sub(/[ \t\r]+$/, "", v)
  q = sprintf("%c", 39)
  if (length(v) >= 2 && ((substr(v, 1, 1) == "\"" && substr(v, length(v), 1) == "\"") || (substr(v, 1, 1) == q && substr(v, length(v), 1) == q))) v = substr(v, 2, length(v) - 2)
  return v
}
function plain(v) { return v ~ /^[A-Za-z0-9._:-]+$/ ? v : "" }
function reset() { api = ""; kind = ""; name = ""; ns = ""; hasns = 0; meta = 0 }
function flush(  a, n) {
  if (plain(kind) != "" && plain(name) != "") {
    a = api ~ /^[A-Za-z0-9._:\/-]+$/ ? api : ""
    n = hasns ? plain(ns) : ENVIRON["YD_NS"]
    if (count++) printf ",\n"
    printf "{\"api\":\"%s\",\"kind\":\"%s\",\"namespace\":\"%s\",\"name\":\"%s\",\"change\":\"REMOVE\"}", a, kind, n, name
  }
}
BEGIN { count = 0; print "["; reset() }
/^---/ { flush(); reset(); next }
/^[^ \t#]/ {
  meta = 0
  if ($0 ~ /^apiVersion:/) api = clean($0)
  else if ($0 ~ /^kind:/) kind = clean($0)
  else if ($0 ~ /^metadata:[ \t]*$/) meta = 1
  next
}
meta && /^  [^ \t#]/ {
  if ($0 ~ /^  name:/) name = clean($0)
  else if ($0 ~ /^  namespace:/) { ns = clean($0); hasns = 1 }
  next
}
END { flush(); print "\n]" }`

// UninstallInspectScript is helm-uninstall's inspect task: the release's
// resources as REMOVE entries (kinds and names only), or revision 0 and no
// entries when the release is not installed.
func UninstallInspectScript(in ScriptInput) (string, error) {
	c, err := releaseOnly(in)
	if err != nil {
		return "", err
	}
	b := newScriptBuilder(c)
	b.history(c)
	b.line(`: > "$yd_tmp/changes.json"`)
	b.line(`if [ "$yd_cur" -gt 0 ]; then`)
	b.line(`  { helm get manifest %s -n %s 2> "$yd_tmp/err" && echo 0 > "$yd_tmp/rc" || echo $? > "$yd_tmp/rc"; } | YD_NS=%s awk %s > "$yd_tmp/changes.json"`,
		quote(in.Release), quote(in.Namespace), quote(in.Namespace), quote(manifestAwk))
	b.line(`  [ "$(cat "$yd_tmp/rc")" = 0 ] || { yd_errs; yd_fail %d 'helm could not read the release'; }`, ExitHelmFailed)
	b.line(`fi`)
	b.keepInspect(c, "revision=%s\n", `"$yd_cur"`)
	return b.String(), nil
}

// UninstallScript is helm-uninstall's act task; it refuses unless the release is still at m.Revision.
func UninstallScript(in ScriptInput, m Meta) (string, error) {
	c, err := releaseOnly(in)
	if err != nil {
		return "", err
	}
	if in.HelmTimeout < time.Second {
		return "", errors.New("helm: HelmTimeout must be at least a second")
	}
	if m.Revision < 1 {
		return "", errors.New("helm: Meta.Revision is 0: there is nothing to uninstall")
	}
	b := newScriptBuilder(c)
	b.history(c)
	b.requireRevision(m.Revision)
	b.line(`helm uninstall %s -n %s %s > /dev/null 2> "$yd_tmp/err" || { yd_errs; yd_fail %d 'helm uninstall failed'; }`,
		quote(in.Release), quote(in.Namespace), c.timeoutFlags(), ExitHelmFailed)
	b.keepResult(c, `0`)
	return b.String(), nil
}
