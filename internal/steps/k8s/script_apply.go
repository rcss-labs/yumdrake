package k8s

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/kubescript"
)

// Task A (apply): k8s-apply.
//
// Both tasks render the manifests the same way (a plain folder or file, or
// kustomize), label every object with ApplySetLabel offline, refuse anything
// that is not a namespaced object of the step's namespace, and hash the
// labelled render. The inspect task diffs it server-side and keeps only the
// identities from the diff's file headers (never its body), plus the prune
// candidates when the plan allows a prune. The act task renders again and
// applies only when the render hash, the diffed identities and the prune
// candidates are exactly the inspected ones.

// KeyRenderDiff is the hex SHA-256 of the server-side diff's body, its file
// headers (temp paths and times) left out; the act task requires the same.
const KeyRenderDiff = "render_diff"

var (
	applySetPattern = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	renderPattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	objKindPattern  = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,62}$`)
	objNamePattern  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
)

// applyShell is the part of the script the inspect and act tasks share. The
// @...@ words are exit statuses; $yd_src, $yd_kust, $yd_label, $yd_allow and
// $yd_ns are set before it.
const applyShell = `unset KUBECTL_EXTERNAL_DIFF
yd_render() {
  yd_raw="$yd_tmp/raw.yaml"; yd_res="$yd_tmp/render.yaml"
  : > "$yd_raw"
  if [ -d "$yd_src" ]; then
    yd_has_kust=0
    for yd_f in kustomization.yaml kustomization.yml Kustomization; do
      if [ -f "$yd_src/$yd_f" ]; then yd_has_kust=1; fi
    done
    if [ "$yd_kust" = 1 ] && [ "$yd_has_kust" = 0 ]; then yd_fail @RENDER@ 'kustomize: true, but the folder has no kustomization file'; fi
    if [ "$yd_has_kust" = 1 ]; then
      kubectl kustomize "$yd_src" > "$yd_raw" 2>"$yd_tmp/err" || { yd_errs; yd_fail @RENDER@ 'kustomize failed'; }
    else
      for yd_f in "$yd_src"/*.yaml "$yd_src"/*.yml; do
        if [ -f "$yd_f" ]; then printf '%s\n' "$yd_f"; fi
      done | LC_ALL=C sort > "$yd_tmp/files"
      yd_n=0
      while IFS= read -r yd_f; do
        if [ "$yd_n" -gt 0 ]; then printf -- '---\n' >> "$yd_raw"; fi
        cat "$yd_f" >> "$yd_raw" || yd_fail @RENDER@ 'a manifest could not be read'
        printf '\n' >> "$yd_raw"
        yd_n=$((yd_n + 1))
      done < "$yd_tmp/files"
      [ "$yd_n" -gt 0 ] || yd_fail @RENDER@ 'the folder holds no .yaml or .yml manifest'
    fi
  elif [ -f "$yd_src" ]; then
    if [ "$yd_kust" = 1 ]; then yd_fail @RENDER@ 'kustomize: true, but the path is a file'; fi
    cat "$yd_src" > "$yd_raw" || yd_fail @RENDER@ 'the manifest could not be read'
  else
    yd_fail @RENDER@ 'the manifests path does not exist in the workspace'
  fi
  kubectl label --local -f "$yd_raw" --overwrite -o json "$yd_label" > "$yd_res" 2>"$yd_tmp/err" || { yd_errs; yd_fail @RENDER@ 'the manifests could not be read or labelled'; }
  kubectl patch --local --type=merge -p '{}' -f "$yd_res" -o 'jsonpath={.apiVersion}|{.kind}|{.metadata.name}|{.metadata.namespace}{"\n"}' > "$yd_tmp/idl" 2>"$yd_tmp/err" || { yd_errs; yd_fail @RENDER@ 'the objects could not be listed'; }
  awk -F'|' '
{
  if (NF != 4 || $0 ~ /[ \t]/) { bad = 1; next }
  i = index($1, "/")
  print (i ? substr($1, 1, i - 1) : "") "/" $2, ($3 == "" ? "-" : $3), ($4 == "" ? "-" : $4)
}
END { exit bad }' "$yd_tmp/idl" > "$yd_tmp/objs" || yd_fail @RENDER@ 'an object identity in the manifests could not be read'
  [ -s "$yd_tmp/objs" ] || yd_fail @RENDER@ 'the manifests hold no object'
  kubectl api-resources --namespaced=true --no-headers -o wide > "$yd_tmp/nsres" 2>"$yd_tmp/err" || [ -s "$yd_tmp/nsres" ] || { yd_errs; yd_fail @KUBECTL@ 'kubectl api-resources failed'; }
  awk -v ns="$yd_ns" '
function safe(s) { gsub(/[^A-Za-z0-9._-]/, "?", s); return substr(s, 1, 80) }
NR == FNR {
  for (i = 3; i <= NF; i++) if ($i == "true" || $i == "false") break
  if (i <= NF && $i == "true") { v = $(i - 1); j = index(v, "/"); ok[(j ? substr(v, 1, j - 1) : "") "/" $(i + 1)] = 1 }
  next
}
{
  kind = substr($1, index($1, "/") + 1)
  if (kind ~ /List$/) { print "refused: " safe(kind) " is a List kind; list the objects separately"; bad = 1; next }
  if ($2 == "-") { print "refused: a " safe(kind) " has no name"; bad = 1; next }
  if (!($1 in ok)) { print "refused: " safe(kind) "/" safe($2) " is not a namespaced kind of the cluster"; bad = 1; next }
  if ($3 != "-" && $3 != ns) { print "refused: " safe(kind) "/" safe($2) " is in another namespace"; bad = 1 }
}
END { exit bad }' "$yd_tmp/nsres" "$yd_tmp/objs" > "$yd_tmp/refused" || { head -n 5 "$yd_tmp/refused" >&2; yd_fail @REFUSED@ 'the manifests are refused'; }
  yd_render_hash=$(sha256sum < "$yd_res" | awk '{ print $1 }')
  case $yd_render_hash in *[!0-9a-f]*) yd_render_hash= ;; esac
  [ "${#yd_render_hash}" -eq 64 ] || yd_fail @RENDER@ 'could not hash the render'
}
yd_diff() {
  kubectl --request-timeout=60s -n "$yd_ns" diff --server-side --field-manager=yumdrake -f "$yd_res" > "$yd_tmp/diff.out" 2>"$yd_tmp/err" && echo 0 > "$yd_tmp/rc" || echo $? > "$yd_tmp/rc"
  awk '
function emit() { if (id != "") print (add ? "add" : "change"), kind, name; id = "" }
/^diff / {
  emit(); id = "x"; add = 0
  n = split($NF, p, "/"); m = split(p[n], a, ".")
  for (i = 1; i <= m; i++) if (a[i] ~ /^v[0-9]+((alpha|beta)[0-9]+)?$/) break
  if (i + 3 > m) { id = ""; print "bad - -"; next }
  kind = a[i + 1]; name = a[i + 3]
  for (j = i + 4; j <= m; j++) name = name "." a[j]
  next
}
/^@@ -0,0 / { add = 1 }
END { emit() }' "$yd_tmp/diff.out" > "$yd_tmp/ids.raw"
  yd_rc=$(cat "$yd_tmp/rc")
  case $yd_rc in 0|1) ;; *) yd_errs; yd_fail @KUBECTL@ 'kubectl diff failed' ;; esac
  yd_diff_hash=$(awk '/^diff / { h = 1; skip = 0; next } /^@@ -0,0 / { h = 0; skip = 1; next } skip { next } /^@@/ { h = 0 } h && /^(---|\+\+\+) / { next } /^[-+ ]  (uid|creationTimestamp|resourceVersion|generation):/ { next } { print }' "$yd_tmp/diff.out" | sha256sum | awk '{ print $1 }')
  rm -f "$yd_tmp/diff.out"
  case $yd_diff_hash in *[!0-9a-f]*) yd_diff_hash= ;; esac
  [ "${#yd_diff_hash}" -eq 64 ] || yd_fail @KUBECTL@ 'could not hash the diff'
  LC_ALL=C sort -u "$yd_tmp/ids.raw" > "$yd_tmp/ids"
  if [ "$(awk '$1 == "bad" { n++ } END { print n + 0 }' "$yd_tmp/ids")" -gt 0 ]; then yd_fail @KUBECTL@ 'could not read the identities in the diff'; fi
  if [ "$yd_rc" = 1 ] && [ ! -s "$yd_tmp/ids" ]; then yd_fail @KUBECTL@ 'kubectl diff found a change but named no object'; fi
}
yd_prune() {
  : > "$yd_tmp/prune.raw"
  kubectl api-resources --namespaced=true --verbs=list,delete --no-headers -o wide > "$yd_tmp/pres" 2>"$yd_tmp/err" || [ -s "$yd_tmp/pres" ] || { yd_errs; yd_fail @KUBECTL@ 'kubectl api-resources failed'; }
  awk '
{
  for (i = 3; i <= NF; i++) if ($i == "true" || $i == "false") break
  if (i > NF || $i != "true" || $1 ~ /\//) next
  g = $(i - 1); j = index(g, "/"); g = (j ? substr(g, 1, j - 1) : "")
  r = (g == "" ? $1 : $1 "." g)
  if (r == "events" || r == "events.events.k8s.io" || r == "endpoints" || r == "endpointslices.discovery.k8s.io") next
  print r
}' "$yd_tmp/pres" | LC_ALL=C sort -u > "$yd_tmp/reslist"
  while IFS= read -r yd_r; do
    if yd_k get "$yd_r" -l "$yd_label" -o 'jsonpath={range .items[*]}{.kind}{" "}{.metadata.name}{" o="}{.metadata.ownerReferences[0].kind}{"\n"}{end}' > "$yd_tmp/one" 2>/dev/null; then
      awk 'NF == 3 && $3 == "o=" { print "prune", $1, $2 }' "$yd_tmp/one" >> "$yd_tmp/prune.raw"
    fi
  done < "$yd_tmp/reslist"
  awk 'NR == FNR { split($1, a, "/"); r[substr($1, index($1, "/") + 1) " " $2] = 1; next } !(($2 " " $3) in r)' "$yd_tmp/objs" "$yd_tmp/prune.raw" | LC_ALL=C sort -u > "$yd_tmp/prune"
}
yd_scan() {
  yd_diff
  : > "$yd_tmp/prune"
  if [ "$yd_allow" = 1 ]; then yd_prune; fi
  yd_rm=$(awk 'END { print NR }' "$yd_tmp/prune")
  [ "$yd_rm" -le @MAX@ ] || yd_fail @REFUSED@ 'too many objects to prune safely'
  yd_add=$(awk '$1 == "add" { n++ } END { print n + 0 }' "$yd_tmp/ids")
  yd_chg=$(awk '$1 == "change" { n++ } END { print n + 0 }' "$yd_tmp/ids")
  yd_total=$((yd_add + yd_chg + yd_rm))
  { cat "$yd_tmp/prune"; cat "$yd_tmp/ids"; } > "$yd_tmp/list"
}
`

// applyHead makes the builder and writes what both tasks share.
func applyHead(in ScriptInput) (*builder, error) {
	p := in.Plan
	if !applySetPattern.MatchString(p.ApplySet) {
		return nil, errors.New("k8s: ApplySet is not usable")
	}
	if p.From == "" {
		return nil, errors.New("k8s: From is empty")
	}
	src := path.Join(p.From, p.Manifests)
	if err := spec.ValidWorkspacePath(src); err != nil {
		return nil, fmt.Errorf("k8s: manifests path %q: %w", src, err)
	}
	if src != path.Clean(p.From) && !strings.HasPrefix(src, path.Clean(p.From)+"/") {
		return nil, errors.New("k8s: Manifests leaves From")
	}
	b, err := newBuilder(in)
	if err != nil {
		return nil, err
	}
	allow := 0
	if p.AllowPrune {
		allow = 1
	}
	kust := 0
	if p.Kustomize {
		kust = 1
	}
	b.Line(`yd_src=%s`, kubescript.Rel(src))
	b.Line(`yd_kust=%d`, kust)
	b.Line(`yd_allow=%d`, allow)
	b.Line(`yd_label=%s`, kubescript.Quote(ApplySetLabel+"="+p.ApplySet))
	b.Raw(strings.NewReplacer("@RENDER@", strconv.Itoa(ExitRender), "@KUBECTL@", strconv.Itoa(ExitKubectl),
		"@REFUSED@", strconv.Itoa(ExitRefused), "@MAX@", strconv.Itoa(MaxObjects)).Replace(applyShell))
	return b, nil
}

func applyInspectScript(in ScriptInput) (string, error) {
	b, err := applyHead(in)
	if err != nil {
		return "", err
	}
	b.Line(`yd_render`)
	b.Line(`yd_scan`)
	b.report(KeyChanges, `"$yd_total"`)
	b.report("add", `"$yd_add"`)
	b.report("change", `"$yd_chg"`)
	b.report("remove", `"$yd_rm"`)
	b.report(KeyRender, `"$yd_render_hash"`)
	b.report(KeyRenderDiff, `"$yd_diff_hash"`)
	b.Line(`head -n %d "$yd_tmp/list" | awk '{ printf "%%s\t%%s\t%%s\t-\t-\t-\t-\t-\t-\t-\n", $2, $3, $1 }' > %s`, MaxObjects+1, b.objectsPath())
	return b.keep(), nil
}

// expectedList is the inspected objects as the scan lists them: the prune
// lines, then the diffed ones, each sorted.
func expectedList(in ScriptInput) (lines []string, add, change, remove int, render string, err error) {
	ins := in.Inspected
	render = ins.Report[KeyRender]
	if !renderPattern.MatchString(render) || !renderPattern.MatchString(ins.Report[KeyRenderDiff]) {
		return nil, 0, 0, 0, "", errors.New("k8s: the inspection has no usable render or diff hash")
	}
	counts := map[string]*int{"add": &add, "change": &change, "remove": &remove}
	for k, p := range counts {
		n, convErr := strconv.Atoi(ins.Report[k])
		if convErr != nil || n < 0 {
			return nil, 0, 0, 0, "", fmt.Errorf("k8s: the inspection has no usable %s count", k)
		}
		*p = n
	}
	var prune, diffed []string
	for _, o := range ins.Objects {
		if !objKindPattern.MatchString(o.Kind) || !objNamePattern.MatchString(o.Name) {
			return nil, 0, 0, 0, "", errors.New("k8s: the inspection lists an unusable object")
		}
		line := o.Change + " " + o.Kind + " " + o.Name
		switch o.Change {
		case "prune":
			if !in.Plan.AllowPrune {
				return nil, 0, 0, 0, "", errors.New("k8s: the inspection lists a prune the plan does not allow")
			}
			prune = append(prune, line)
		case "add", "change":
			diffed = append(diffed, line)
		default:
			return nil, 0, 0, 0, "", fmt.Errorf("k8s: the inspection lists a %q object", o.Change)
		}
	}
	sort.Strings(prune)
	sort.Strings(diffed)
	return append(prune, diffed...), add, change, remove, render, nil
}

func applyScript(in ScriptInput) (string, error) {
	if in.Inspected == nil {
		return "", errors.New("k8s: the act task needs the inspection")
	}
	lines, add, change, remove, render, err := expectedList(in)
	if err != nil {
		return "", err
	}
	if !in.Plan.AllowPrune && remove != 0 {
		return "", errors.New("k8s: the inspection counts a prune the plan does not allow")
	}
	b, err := applyHead(in)
	if err != nil {
		return "", err
	}
	stale := kubescript.Quote("the manifests or the cluster changed since the diff; nothing was changed")
	b.Line(`yd_render`)
	b.Line(`[ "$yd_render_hash" = %s ] || yd_fail %d %s`, kubescript.Quote(render), ExitStale, stale)
	b.Line(`yd_scan`)
	b.Line(`: > "$yd_tmp/expected"`)
	for _, l := range lines {
		b.Line(`printf '%%s\n' %s >> "$yd_tmp/expected"`, kubescript.Quote(l))
	}
	b.Line(`[ "$yd_diff_hash" = %s ] || yd_fail %d %s`, kubescript.Quote(in.Inspected.Report[KeyRenderDiff]), ExitStale, stale)
	b.Line(`[ "$yd_add" -eq %d ] && [ "$yd_chg" -eq %d ] && [ "$yd_rm" -eq %d ] || yd_fail %d %s`, add, change, remove, ExitStale, stale)
	b.Line(`[ "$(head -n %d "$yd_tmp/list")" = "$(cat "$yd_tmp/expected")" ] || yd_fail %d %s`, MaxObjects, ExitStale, stale)
	b.Line(`yd_k apply --server-side --field-manager=yumdrake -f "$yd_res" >/dev/null || { yd_errs; yd_fail %d 'kubectl apply failed'; }`, ExitKubectl)
	b.Line(`while read -r yd_c yd_kind yd_name; do`)
	b.Line(`  yd_k delete "$yd_kind" -l "$yd_label" --field-selector "metadata.name=$yd_name" --ignore-not-found >/dev/null || { yd_errs; yd_fail %d 'applied, but a prune delete failed'; }`, ExitPartial)
	b.Line(`done < "$yd_tmp/prune"`)
	b.report("add", `"$yd_add"`)
	b.report("change", `"$yd_chg"`)
	b.report("remove", `"$yd_rm"`)
	b.report("changed", `true`)
	return b.keep(), nil
}
