#!/bin/sh
# Fake kubectl for the script tests. Every call is logged, one line of
# arguments each, to $FAKE_K8S_DIR/kubectl.log. `version --client` prints
# $FAKE_K8S_DIR/version (default v1.31.2) and `get namespace` succeeds unless
# $FAKE_K8S_DIR/no-namespace (NotFound) or namespace-forbidden (Forbidden) exists. Everything else goes to the test's
# handler, $FAKE_K8S_DIR/handler (sourced with the same arguments, stdin
# kept), which prints what kubectl would and exits with its status; without
# a handler the call fails.
d=${FAKE_K8S_DIR:?}
printf '%s\n' "$*" >> "$d/kubectl.log"
yd_args=$*
case " $yd_args " in
*" version --client "*)
	v=v1.31.2; [ -f "$d/version" ] && v=$(cat "$d/version")
	printf 'Client Version: %s\nKustomize Version: v5.4.2\n' "$v"; exit 0 ;;
*" get namespace "*)
	[ -f "$d/namespace-forbidden" ] && { echo 'Error from server (Forbidden): namespaces "x" is forbidden' >&2; exit 1; }
	[ -f "$d/no-namespace" ] && { echo 'Error from server (NotFound): namespaces "x" not found' >&2; exit 1; }
	echo "namespace/x"; exit 0 ;;
esac
[ -f "$d/handler" ] || { echo "fake kubectl: unexpected: $*" >&2; exit 64; }
. "$d/handler"
