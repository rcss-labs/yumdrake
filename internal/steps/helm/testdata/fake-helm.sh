#!/bin/sh
# A stand-in for the helm binary (and the helm-diff plugin), for the script
# tests. It logs every call to $FAKE_HELM_DIR/log as "<arguments> | pw=<set|unset>"
# and keeps the release's revision in $FAKE_HELM_DIR/revision (0: not installed).
#
# Environment:
#   FAKE_HELM_DIR          state folder (required)
#   FAKE_HELM_VERSION      what `helm version` reports (default v3.16.2)
#   FAKE_HELM_DIFF_PLUGIN  the helm-diff version `plugin list` shows (default 3.9.11; "-": no plugin)
#   FAKE_HELM_FAIL         space-separated commands that fail: registry-login repo-add pull package
#                          history diff get-manifest upgrade rollback uninstall
#   FAKE_HELM_CHART        content of a pulled chart archive (default chart-bytes)
#   FAKE_HELM_DIFF_JSON    what `diff --output json` prints
#   FAKE_HELM_DIFF_TEXT    what `diff --output diff` prints (default SECRET-RENDER-VALUE)
#   FAKE_HELM_MANIFEST     file that `get manifest` prints
#                          history-after: history fails once an upgrade, rollback or uninstall ran
#   FAKE_HELM_ERROR        the error line a failing upgrade prints (default: UPGRADE FAILED: context deadline exceeded)
#   FAKE_HELM_HISTORY      revisions `history` lists, e.g. "2 3 4" (default 1..revision)
d=${FAKE_HELM_DIR:?}
pw="unset"
[ -z "${YD_HELM_REPO_PASSWORD:-}" ] || pw="set"
printf '%s | pw=%s\n' "$*" "$pw" >> "$d/log"
fails=" ${FAKE_HELM_FAIL:-} "
failing() { case $fails in *" $1 "*) return 0 ;; esac; return 1; }
die() { printf '%s\n' "$1" >&2; exit 1; }
revision() { cat "$d/revision"; }
cmd=${1:-}
[ $# -gt 0 ] && shift
case $cmd in
version)
	echo "${FAKE_HELM_VERSION:-v3.16.2}"
	;;
env)
	[ "${1:-}" = HELM_PLUGINS ] && echo /fake/plugins
	exit 0
	;;
plugin)
	echo "NAME	VERSION	DESCRIPTION"
	[ "${FAKE_HELM_DIFF_PLUGIN:-3.9.11}" = - ] || printf 'diff\t%s\tPreview helm upgrade changes as a diff\n' "${FAKE_HELM_DIFF_PLUGIN:-3.9.11}"
	;;
registry | repo)
	sub=$1
	read -r secret
	printf 'stdin=%s\n' "$secret" >> "$d/log"
	if failing "$cmd-$sub"; then die "Error: unauthorized: bad credentials"; fi
	echo "Login Succeeded"
	;;
pull | package)
	ref=$1
	shift
	dest=. ver=0.1.0
	while [ $# -gt 0 ]; do
		case $1 in
		-d) dest=$2; shift 2 ;;
		--version) ver=$2; shift 2 ;;
		*) shift ;;
		esac
	done
	if failing "$cmd"; then die "Error: could not get the chart"; fi
	[ "$cmd" = package ] && { [ -d "$ref" ] || die "Error: path $ref not found"; }
	printf '%s' "${FAKE_HELM_CHART:-chart-bytes}" > "$dest/${ref##*/}-$ver.tgz"
	echo "Pulled: SECRET-STDOUT"
	;;
history)
	rev=$(revision)
	if failing history || { failing history-after && [ -f "$d/changed" ]; }; then die "Error: Kubernetes cluster unreachable"; fi
	[ "$rev" -gt 0 ] || die "Error: release: not found"
	revs=${FAKE_HELM_HISTORY:-}
	if [ -z "$revs" ]; then
		i=1
		while [ "$i" -le "$rev" ]; do revs="$revs $i"; i=$((i + 1)); done
	fi
	out=
	for r in $revs; do
		out="$out${out:+,}{\"revision\":$r,\"updated\":\"2026-01-01T00:00:00Z\",\"status\":\"deployed\",\"chart\":\"web-1.0.0\",\"app_version\":\"1\",\"description\":\"Upgrade complete\"}"
	done
	printf '[%s]\n' "$out"
	;;
diff)
	if failing diff; then die "Error: helm diff failed"; fi
	format="diff"
	while [ $# -gt 0 ]; do
		case $1 in
		--output) format=$2; shift 2 ;;
		*) shift ;;
		esac
	done
	if [ "$format" = json ]; then
		default='[{"api":"apps/v1","kind":"Deployment","namespace":"web","name":"web","change":"MODIFY"}]'
		echo "${FAKE_HELM_DIFF_JSON-$default}"
	else
		echo "${FAKE_HELM_DIFF_TEXT:-SECRET-RENDER-VALUE}"
	fi
	;;
get)
	if failing get-manifest; then die "Error: could not get the manifest"; fi
	cat "${FAKE_HELM_MANIFEST:?}"
	;;
upgrade)
	echo "NOTES: SECRET-STDOUT"
	if failing upgrade; then
		echo "password=hunter2-in-stderr" >&2
		die "${FAKE_HELM_ERROR:-Error: UPGRADE FAILED: context deadline exceeded}"
	fi
	echo $(($(revision) + 1)) > "$d/revision"
	: > "$d/changed"
	;;
rollback)
	echo "NOTES: SECRET-STDOUT"
	if failing rollback; then die "Error: rollback failed"; fi
	echo $(($(revision) + 1)) > "$d/revision"
	: > "$d/changed"
	;;
uninstall)
	echo "release uninstalled SECRET-STDOUT"
	if failing uninstall; then die "Error: uninstall failed"; fi
	echo 0 > "$d/revision"
	;;
*)
	echo "fake helm: unexpected command: $cmd $*" >&2
	exit 64
	;;
esac
