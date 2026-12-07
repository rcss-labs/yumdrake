#!/usr/bin/env bash
# Runs one shard of a go test invocation so CI can split a long suite across parallel jobs.
#
# Every top-level Test function found in the packages' _test.go files is assigned to a shard by a stable hash of
# its name. Shard 0 is the catch-all: it runs every package with -skip for the tests the other shards own, so a
# test this script cannot see (an Example, a Fuzz seed run, a test added in an unusual way) still runs exactly
# once, and a new package or test needs no change here.
set -euo pipefail

usage() {
	cat <<'EOF'
Usage: scripts/go-test-shard.sh SHARD COUNT [go test flags...] -- PACKAGE_PATTERN...

  SHARD            zero-based index of the shard to run (0 is the catch-all)
  COUNT            number of shards
  go test flags    passed through, e.g. -race -tags integration -timeout 25m
  PACKAGE_PATTERN  packages to test, e.g. ./... or ./test/e2e/...

Example: scripts/go-test-shard.sh 1 4 -race -tags integration -timeout 25m -- ./...
EOF
}

if [ "$#" -lt 4 ] || [ "${1:-}" = "-h" ] || [ "${1:-}" = "--help" ]; then
	usage
	exit 2
fi

shard="$1"
count="$2"
shift 2
case "$shard$count" in
*[!0-9]*)
	echo "go-test-shard: SHARD and COUNT must be numbers" >&2
	exit 2
	;;
esac
if [ "$count" -lt 1 ] || [ "$shard" -ge "$count" ]; then
	echo "go-test-shard: SHARD must be in 0..COUNT-1" >&2
	exit 2
fi

flags=()
while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do
	flags+=("$1")
	shift
done
if [ "$#" -lt 2 ]; then
	echo "go-test-shard: missing -- PACKAGE_PATTERN" >&2
	usage
	exit 2
fi
shift
patterns=("$@")

# The build tags are needed to list the right files; take them from the pass-through flags.
tags=""
for ((i = 0; i < ${#flags[@]}; i++)); do
	case "${flags[$i]}" in
	-tags) tags="${flags[$((i + 1))]:-}" ;;
	-tags=*) tags="${flags[$i]#-tags=}" ;;
	esac
done

# "<package dir> <test name>" for every top-level test in the selected packages, for the given build tags.
listing="$(go list -tags "$tags" -f '{{$dir := .Dir}}{{range .TestGoFiles}}{{$dir}}/{{.}} {{end}}{{range .XTestGoFiles}}{{$dir}}/{{.}} {{end}}' "${patterns[@]}" |
	tr ' ' '\n' | sed '/^$/d' |
	xargs -r grep -H -o -E '^func Test[A-Za-z0-9_]*\(' |
	sed -E 's#^(.*)/[^/]*_test\.go:func (Test[A-Za-z0-9_]*)\($#\1 \2#' | sort -u)"

# A stable string hash (the same on every machine) picks each test's shard.
assigned="$(printf '%s\n' "$listing" | awk -v count="$count" 'NF == 2 {
	h = 0
	for (i = 1; i <= length($2); i++) h = (h * 31 + index("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_", substr($2, i, 1))) % 1000003
	print h % count, $1, $2
}')"

join_names() { awk '{print $3}' | sort -u | paste -s -d '|' -; }

if [ "$shard" -eq 0 ]; then
	others="$(printf '%s\n' "$assigned" | awk '$1 != 0' | join_names)"
	echo "go-test-shard: shard 0/$count runs everything except $(printf '%s\n' "$assigned" | awk '$1 != 0' | wc -l | tr -d ' ') tests owned by other shards"
	if [ -n "$others" ]; then
		exec go test "${flags[@]}" -skip "^($others)\$" "${patterns[@]}"
	fi
	exec go test "${flags[@]}" "${patterns[@]}"
fi

mine="$(printf '%s\n' "$assigned" | awk -v s="$shard" '$1 == s')"
if [ -z "$mine" ]; then
	echo "go-test-shard: shard $shard/$count owns no tests"
	exit 0
fi
names="$(printf '%s\n' "$mine" | join_names)"
packages=()
while IFS= read -r dir; do packages+=("$dir"); done < <(printf '%s\n' "$mine" | awk '{print $2}' | sort -u)
echo "go-test-shard: shard $shard/$count runs $(printf '%s\n' "$mine" | wc -l | tr -d ' ') tests in ${#packages[@]} packages"
exec go test "${flags[@]}" -run "^($names)\$" "${packages[@]}"
