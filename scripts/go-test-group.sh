#!/usr/bin/env bash
# Runs a named group of integration or end-to-end tests, so CI can split the suites into jobs named after what
# they test (see scripts/test-groups.conf for the groups).
#
# Only test functions defined in files whose //go:build line requires the suite tag are selected, so plain unit
# tests (which `make test` already runs) are not run again. Each selected test is run by name with an anchored
# -run regex. Example and Fuzz functions are plain unit tests and are left to `make test` too.
set -euo pipefail

usage() {
	cat <<'USAGE'
Usage:
  scripts/go-test-group.sh groups SUITE
  scripts/go-test-group.sh check SUITE
  scripts/go-test-group.sh list SUITE GROUP
  scripts/go-test-group.sh run SUITE GROUP [go test flags...]

  SUITE  integration or e2e (the build tag; also passed to go test as -tags SUITE), or one of the critical suites:
         critical-unit (no tag), critical-integration (tag integration), critical-e2e (tag e2e). The critical suites
         are an allow-list (see the end of scripts/test-groups.conf): what every pull request runs.
  GROUP  a slug from scripts/test-groups.conf, or "all" for every group of the suite

  groups  print the group slugs of the suite
  check   fail if two groups claim one test, a group claims nothing, or a test is claimed by no group (the critical
          suites need not claim every test, but every row must match a test)
  list    print "<package dir> <test name>" for the group
  run     run the group's tests; go test flags (-race -count=1 -timeout 25m ...) are passed through

Exit codes: 0 ok, 1 tests failed, 2 usage error, 3 group definitions are wrong (overlap, empty or unknown group).

Example: scripts/go-test-group.sh run integration engine -race -count=1 -timeout 25m
USAGE
}

die_usage() {
	echo "go-test-group: $1" >&2
	usage >&2
	exit 2
}

if [ "$#" -lt 1 ] || [ "$1" = "-h" ] || [ "$1" = "--help" ]; then
	usage
	[ "$#" -ge 1 ] && exit 0
	exit 2
fi

command_name="$1"
shift
case "$command_name" in
groups | check)
	[ "$#" -eq 1 ] || die_usage "$command_name takes SUITE"
	;;
list)
	[ "$#" -eq 2 ] || die_usage "list takes SUITE GROUP"
	;;
run)
	[ "$#" -ge 2 ] || die_usage "run takes SUITE GROUP [go test flags...]"
	;;
*)
	die_usage "unknown command $command_name"
	;;
esac

suite="$1"
shift
case "$suite" in
integration | e2e) tag="$suite" ;;
critical-unit) tag="" ;;
critical-integration) tag="integration" ;;
critical-e2e) tag="e2e" ;;
*) die_usage "SUITE must be integration, e2e, critical-unit, critical-integration or critical-e2e" ;;
esac
critical=0
case "$suite" in critical-*) critical=1 ;; esac

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
conf="$script_dir/test-groups.conf"
[ -f "$conf" ] || {
	echo "go-test-group: missing $conf" >&2
	exit 3
}
repo_root="$(cd "$script_dir/.." && pwd)"

if [ "$command_name" = "groups" ]; then
	awk -v suite="$suite" '$1 == suite && $0 !~ /^[[:space:]]*#/ {print $2}' "$conf" | awk '!seen[$0]++'
	exit 0
fi

group="${1:-all}"
[ "$command_name" = "check" ] && group="all"
shift || true
flags=("$@")

# Every test function in every test file go list builds under the suite tag, as
# "<package dir> <file> <tagged 0|1> <test name>"; tagged is 1 when the file's //go:build line needs the suite tag.
# shellcheck disable=SC2016 # the Go template and the awk program are meant to stay literal
table="$(cd "$repo_root" && go list -tags "$tag" -f '{{$d := .Dir}}{{range .TestGoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}{{range .XTestGoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}' ./... |
	sed '/^$/d' | sort -u |
	xargs -r awk -v suite="$tag" -v root="$repo_root/" '
		function flush() {
			if (file == "") return
			dir = file
			sub(/\/[^\/]*$/, "", dir)
			sub("^" root, "", dir)
			base = file
			sub(/^.*\//, "", base)
			for (i = 1; i <= n; i++) print dir, base, tagged, names[i]
		}
		FNR == 1 { flush(); file = FILENAME; n = 0; tagged = (suite == "") ? 1 : 0; seen = 0 }
		!seen && /^\/\/go:build / {
			seen = 1
			if (suite == "" || $0 ~ ("(^|[^!A-Za-z0-9_])" suite "([^A-Za-z0-9_]|$)")) tagged = 1
		}
		/^func Test[A-Za-z0-9_]*\(/ {
			name = $2
			sub(/\(.*/, "", name)
			if (name != "TestMain") names[++n] = name
		}
		END { flush() }
	' | sort -u)"

# Assigns every selected test to its group: "<group> <package dir> <test name>". A test claimed twice or by no group
# is reported on stderr and makes the function fail.
assign() {
	awk -v suite="$suite" -v critical="$critical" '
		FNR == NR {
			if ($1 != suite || $0 ~ /^[[:space:]]*#/) next
			ng++
			slug[ng] = $2; pkg[ng] = $3; files[ng] = $4
			next
		}
		$3 != 1 { next }
		{
			dir = $1; base = $2; name = $4
			claims = 0; owner = ""
			for (g = 1; g <= ng; g++) {
				if (files[g] == "REST") continue
				if (!(dir ~ ("^(" pkg[g] ")$"))) continue
				if (files[g] == "ALL") hit = 1
				else if (files[g] ~ /^tests:/) hit = (name ~ ("^" substr(files[g], 7) "$"))
				else hit = (base ~ files[g])
				if (hit) { claims++; owner = owner " " slug[g]; first = slug[g]; firstg = g; rowhits[g]++ }
			}
			if (claims > 1) { printf "overlap: %s %s is claimed by:%s\n", dir, name, owner > "/dev/stderr"; bad = 1; next }
			if (claims == 1) { print first, dir, name, (suite == "critical-unit" && files[firstg] == "ALL") ? 1 : 0; next }
			if (critical) next
			for (g = 1; g <= ng; g++) {
				if (files[g] == "REST" && dir ~ ("^(" pkg[g] ")$")) { print slug[g], dir, name; found = 1; break }
			}
			if (!found) { printf "unclaimed: %s %s is in no group\n", dir, name > "/dev/stderr"; bad = 1 }
			found = 0
		}
		END {
			if (critical) for (g = 1; g <= ng; g++) if (!rowhits[g]) { printf "no test: the %s row \"%s %s\" matches nothing\n", suite, pkg[g], files[g] > "/dev/stderr"; bad = 1 }
			exit bad
		}
	' "$conf" <(printf '%s\n' "$table") | sort -u
}

if ! assigned="$(assign)"; then
	echo "go-test-group: the groups in $conf do not cover the $suite tests exactly once" >&2
	exit 3
fi

slugs="$(awk -v suite="$suite" '$1 == suite && $0 !~ /^[[:space:]]*#/ {print $2}' "$conf" | awk '!seen[$0]++')"
if [ -z "$slugs" ]; then
	echo "go-test-group: no groups for $suite in $conf" >&2
	exit 3
fi
if [ "$group" != "all" ] && ! printf '%s\n' "$slugs" | grep -qx -- "$group"; then
	echo "go-test-group: unknown $suite group '$group' (known: $(printf '%s' "$slugs" | tr '\n' ' '))" >&2
	exit 3
fi

# A test name is unique per claim, but the same name can also exist in another package (as a plain unit test, say).
# go test applies one -run regex to every package of a call, so such a package would run that test too.
status=0
for slug in $slugs; do
	count="$(printf '%s\n' "$assigned" | awk -v s="$slug" '$1 == s' | wc -l | tr -d ' ')"
	if [ "$count" -eq 0 ]; then
		echo "go-test-group: group $slug claims no $suite tests" >&2
		status=3
	fi
done
[ "$status" -eq 0 ] || exit 3

case "$command_name" in
check)
	for slug in $slugs; do
		printf '%s\n' "$assigned" | awk -v s="$slug" '$1 == s {t++; p[$2]=1} END {n=0; for (d in p) n++; printf "go-test-group: %-14s %4d tests in %d packages\n", s, t, n}'
	done
	[ "$critical" -eq 0 ] || echo "go-test-group: critical suite: the tests no row claims are left to the full tier"
	echo "go-test-group: $suite groups cover $(printf '%s\n' "$assigned" | wc -l | tr -d ' ') tests, each exactly once"
	exit 0
	;;
list)
	printf '%s\n' "$assigned" | awk -v s="$group" 's == "all" || $1 == s {print $2, $3}'
	exit 0
	;;
esac

selected="$(printf '%s\n' "$assigned" | awk -v s="$group" '(s == "all" || $1 == s) && $4 != 1 {print $2, $3}')"
# critical-unit rows that name a whole package run it as it is, with no -run.
whole_packages="$(printf '%s\n' "$assigned" | awk -v s="$group" '(s == "all" || $1 == s) && $4 == 1 {print "./" $2}' | sort -u)"

# "<key> <package dir> <test name>": packages that would also run a selected test of another package by name get a
# call of their own (key "own:<dir>"); the rest share one call (key "shared").
plan="$(awk '
	FNR == NR { sel[$1 SUBSEP $2] = 1; dirs[$1] = 1; next }
	{ all[$1 SUBSEP $4] = 1 }
	END {
		for (key in sel) {
			split(key, parts, SUBSEP)
			for (d in dirs) if (d != parts[1] && ((d SUBSEP parts[2]) in all) && !((d SUBSEP parts[2]) in sel)) own[d] = 1
		}
		for (key in sel) {
			split(key, parts, SUBSEP)
			print (parts[1] in own ? "own:" parts[1] : "shared"), parts[1], parts[2]
		}
	}
' <(printf '%s\n' "$selected") <(printf '%s\n' "$table") | sort)"

# One regex is one argument, and Linux caps one argument at 128 KiB, so many tests run in several go test calls.
chunk_bytes=60000
rc=0
total=0
[ -z "$selected" ] || total="$(printf '%s\n' "$selected" | wc -l | tr -d ' ')"
echo "go-test-group: $suite group $group runs $total tests by name and $(printf '%s\n' "$whole_packages" | awk 'NF' | wc -l | tr -d ' ') whole packages"
if [ -n "$whole_packages" ]; then
	wholes=()
	while IFS= read -r dir; do wholes+=("$dir"); done <<<"$whole_packages"
	(cd "$repo_root" && go test ${tag:+-tags "$tag"} ${flags[@]+"${flags[@]}"} "${wholes[@]}") || rc=1
fi
while IFS= read -r key; do
	[ -n "$key" ] || continue
	rows="$(printf '%s\n' "$plan" | awk -v k="$key" '$1 == k')"
	packages=()
	while IFS= read -r dir; do packages+=("./$dir"); done < <(printf '%s\n' "$rows" | awk '{print $2}' | sort -u)
	regexes="$(printf '%s\n' "$rows" | awk '{print $3}' | sort -u | awk -v max="$chunk_bytes" '
		{ if (cur != "" && length(cur) + length($0) + 1 > max) { print cur; cur = "" }
		  cur = (cur == "" ? $0 : cur "|" $0) }
		END { if (cur != "") print cur }')"
	while IFS= read -r names; do
		[ -n "$names" ] || continue
		(cd "$repo_root" && go test -tags "$tag" ${flags[@]+"${flags[@]}"} -run "^($names)\$" "${packages[@]}") || rc=1
	done <<<"$regexes"
done < <(printf '%s\n' "$plan" | awk 'NF {print $1}' | sort -u)
exit "$rc"
