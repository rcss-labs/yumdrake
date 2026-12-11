#!/usr/bin/env bash
# Table-driven test for scripts/ci-changed-code.sh. Run: scripts/ci-changed-code.test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="$here/ci-changed-code.sh"
failures=0

# check NAME EXPECTED FILE...   (no FILE = an empty change list)
check() {
	local name="$1" expected="$2"
	shift 2
	local got
	if [ "$#" -eq 0 ]; then
		got="$("$script" </dev/null)"
	else
		got="$(printf '%s\n' "$@" | "$script")"
	fi
	if [ "$got" = "code=$expected" ]; then
		echo "ok   $name"
	else
		echo "FAIL $name: want code=$expected, got '$got'" >&2
		failures=$((failures + 1))
	fi
}

check "cli only" false cli/cmd/yumdrake/main.go cli/internal/cli/run.go
check "cli and a server Go file" true cli/cmd/yumdrake/main.go internal/api/server.go
check "docs only" false README.md "Yumdrake Docs/cli-reference.md" docs/design.md LICENSE
check "how-to doc" true "Yumdrake Docs/how-to/deploy.md"
check "yaml reference" true "Yumdrake Docs/yaml-reference.md"
check "cli and docs only" false cli/install.sh "Yumdrake Docs/contributing.md"
check "cli workflow only" false .github/workflows/cli.yml
check "cli release workflow only" false .github/workflows/cli-release.yml
check "ci workflow" true .github/workflows/ci.yml
check "assistant module file" true assistant/internal/agent/loop.go
check "assistant workflow" true .github/workflows/assistant.yml
check "makefile" true Makefile
check "golangci config" true .golangci.yml
check "terraform only" false deploy/terraform/main.tf
check "this script" true scripts/ci-changed-code.sh
check "a path that only starts like cli" true cli-extra/main.go
check "empty list" false

# The file can also be given as an argument.
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT
printf 'cli/a.go\ninternal/b.go\n' >"$tmp"
if [ "$("$script" "$tmp")" = "code=true" ]; then echo "ok   file argument"; else echo "FAIL file argument" >&2; failures=$((failures + 1)); fi

if "$script" --help >/dev/null && ! "$script" --bogus >/dev/null 2>&1; then echo "ok   usage"; else echo "FAIL usage" >&2; failures=$((failures + 1)); fi

# --regular: anything outside the CLI, docs included.
check_regular() {
	local name="$1" expected="$2"
	shift 2
	local got
	if [ "$#" -eq 0 ]; then
		got="$("$script" --regular </dev/null)"
	else
		got="$(printf '%s\n' "$@" | "$script" --regular)"
	fi
	if [ "$got" = "regular=$expected" ]; then echo "ok   regular: $name"; else echo "FAIL regular: $name: got '$got'" >&2; failures=$((failures + 1)); fi
}
check_regular "cli only" false cli/a.go .github/workflows/cli.yml .github/workflows/cli-release.yml
check_regular "cli and docs" true cli/a.go README.md
check_regular "terraform only" true deploy/terraform/main.tf
check_regular "empty list" false

if [ "$failures" -ne 0 ]; then
	echo "$failures failure(s)" >&2
	exit 1
fi
