#!/usr/bin/env bash
# Decides whether a change touches "code" for the regular CI (the server, web application and their tests), from a
# list of changed file paths, one per line. Prints code=true or code=false.
#
# Not code: Markdown files, LICENSE, docs/, "Yumdrake Docs/", deploy/terraform/ (it has its own job), and the CLI
# (cli/ and its two workflows), which has its own CI. The how-to guides and the YAML reference in "Yumdrake Docs/"
# are compiled into the web application (the YAML guide is also checked by a Go test), so they count as code.
# The Makefile and .golangci.yml are shared, so they count as code. An empty list is not code.
#
# With --regular it prints regular=true|false instead: whether anything outside the CLI changed at all (docs
# included). The cheap always-on jobs (lint, test, web, terraform) run when it is true, so a CLI-only change
# skips them as well.
set -euo pipefail

usage() {
	cat <<'USAGE'
Usage:
  scripts/ci-changed-code.sh [--regular] [FILE]
  git diff --name-only A...B | scripts/ci-changed-code.sh

Reads changed file paths (one per line) from FILE, or from standard input when FILE is omitted or "-", and prints
code=true when any path counts as code for the regular CI, otherwise code=false. With --regular it prints
regular=true when any path lies outside the CLI (cli/ and the two CLI workflows), otherwise regular=false.

Exit codes: 0 answer printed, 2 usage error or unreadable file.
USAGE
}

mode=code
if [ "${1:-}" = "--regular" ]; then
	mode=regular
	shift
fi
case "${1:-}" in
-h | --help)
	usage
	exit 0
	;;
-* )
	if [ "$1" != "-" ]; then
		echo "unknown option: $1" >&2
		usage >&2
		exit 2
	fi
	;;
esac
if [ "$#" -gt 1 ]; then
	usage >&2
	exit 2
fi

input="${1:--}"
if [ "$input" != "-" ] && [ ! -r "$input" ]; then
	echo "cannot read $input" >&2
	exit 2
fi

files="$(cat -- "$input")"

cli_owned='(^cli/|^\.github/workflows/cli(-release)?\.yml$)'
if [ "$mode" = "regular" ]; then
	outside_cli="$({ printf '%s\n' "$files" | grep -v -E '^$' | grep -v -E "$cli_owned" || true; })"
	if [ -n "$outside_cli" ]; then echo "regular=true"; else echo "regular=false"; fi
	exit 0
fi

# Paths that never count as code.
not_code='(\.md$|^LICENSE$|^docs/|^Yumdrake Docs/|^deploy/terraform/|^cli/|^\.github/workflows/cli(-release)?\.yml$)'
code_files="$({ printf '%s\n' "$files" | grep -v -E '^$' | grep -v -E "$not_code" || true; })"
how_to="$({ printf '%s\n' "$files" | grep -E '^Yumdrake Docs/(how-to/.*\.md|yaml-reference\.md)$' || true; })"

if [ -n "$code_files" ] || [ -n "$how_to" ]; then
	echo "code=true"
else
	echo "code=false"
fi
