#!/usr/bin/env bash
# Runs one shard of a go test invocation so CI can split a long suite across parallel jobs.
#
# Every top-level Test function found in the packages' _test.go files is assigned to a shard by a stable hash of
# its name, and each shard runs the tests it owns with -run. Shard 0 also runs every Example and Fuzz seed corpus,
# which the listing does not see. A new package or test needs no change here.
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

# Each shard passes go test a -run regex of the test names it owns. A regex is one argument, and Linux caps one
# argument at 128 KiB, so a shard with many tests runs them in several go test calls of at most chunk_bytes each.
chunk_bytes=60000

# run_owned LIST PACKAGES... : LIST is "<shard> <package dir> <test name>" lines; runs those tests in PACKAGES.
# Shard 0 adds Example and Fuzz functions (the listing only sees Test functions) to its first call.
run_owned() {
	local list="$1"
	shift
	local rc=0 extra=""
	[ "$shard" -eq 0 ] && extra="Example.*|Fuzz.*"
	local regexes
	regexes="$(printf '%s\n' "$list" | awk 'NF == 3 {print $3}' | sort -u | awk -v max="$chunk_bytes" -v extra="$extra" '
		BEGIN { cur = extra }
		{ if (cur != "" && length(cur) + length($0) + 1 > max) { print cur; cur = "" }
		  cur = (cur == "" ? $0 : cur "|" $0) }
		END { if (cur != "") print cur }')"
	while IFS= read -r names; do
		[ -n "$names" ] || continue
		go test "${flags[@]}" -run "^($names)\$" "$@" || rc=$?
	done <<<"$regexes"
	return "$rc"
}

mine="$(printf '%s\n' "$assigned" | awk -v s="$shard" '$1 == s')"
if [ "$shard" -eq 0 ]; then
	# Shard 0 runs every package so Examples and Fuzz seed corpora in packages without Test functions still run.
	echo "go-test-shard: shard 0/$count runs $(printf '%s\n' "$mine" | sed '/^$/d' | wc -l | tr -d ' ') tests, Examples and Fuzz seeds in ${patterns[*]}"
	run_owned "$mine" "${patterns[@]}"
	exit $?
fi
if [ -z "$mine" ]; then
	echo "go-test-shard: shard $shard/$count owns no tests"
	exit 0
fi
packages=()
while IFS= read -r dir; do packages+=("$dir"); done < <(printf '%s\n' "$mine" | awk '{print $2}' | sort -u)
echo "go-test-shard: shard $shard/$count runs $(printf '%s\n' "$mine" | wc -l | tr -d ' ') tests in ${#packages[@]} packages"
run_owned "$mine" "${packages[@]}"
