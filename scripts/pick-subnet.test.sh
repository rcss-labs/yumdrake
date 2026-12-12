#!/usr/bin/env bash
# Table-driven test for scripts/pick-subnet.sh. Run: scripts/pick-subnet.test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
script="$here/pick-subnet.sh"
failures=0
tmp_dir="$(mktemp -d)"
trap 'rm -rf "$tmp_dir"' EXIT
stdout_file="$tmp_dir/stdout"
stderr_file="$tmp_dir/stderr"
status=0

# pick TAKEN_TEXT CANDIDATE...   (runs the script with TAKEN_TEXT as the --taken file)
pick() {
	local taken="$1"
	shift
	printf '%s' "$taken" >"$tmp_dir/taken"
	status=0
	"$script" --taken "$tmp_dir/taken" "$@" >"$stdout_file" 2>"$stderr_file" || status=$?
}

fail() {
	echo "FAIL $1: $2" >&2
	failures=$((failures + 1))
}

# expect_status NAME WANT
expect_status() {
	if [ "$status" -eq "$2" ]; then echo "ok   $1"; else fail "$1" "want exit $2, got $status"; fi
}

# expect_stdout NAME WANT: stdout equals WANT (trailing newlines ignored)
expect_stdout() {
	local got
	got="$(cat "$stdout_file")"
	if [ "$got" = "$2" ]; then echo "ok   $1"; else fail "$1" "want stdout '$2', got '$got'"; fi
}

# expect_stderr NAME SUBSTRING: stderr contains SUBSTRING
expect_stderr() {
	if grep -qF -- "$2" "$stderr_file"; then echo "ok   $1"; else fail "$1" "stderr lacks '$2'; got '$(cat "$stderr_file")'"; fi
}

pick "" 172.29.77.0/24 10.213.77.0/24
expect_status "no taken networks: exit 0" 0
expect_stdout "no taken networks: first candidate with address .10" $'subnet=172.29.77.0/24\naddress=172.29.77.10'

pick $'rcss-bank-savings_app 172.29.0.0/16\n' 172.29.77.0/24 10.213.77.0/24
expect_status "first candidate inside a /16: exit 0" 0
expect_stdout "first candidate inside a /16: second candidate picked" $'subnet=10.213.77.0/24\naddress=10.213.77.10'
expect_stderr "first candidate inside a /16: stderr names the network" "pick-subnet: 172.29.77.0/24 overlaps rcss-bank-savings_app (172.29.0.0/16)"

pick $'a 172.29.0.0/16\nb 10.213.0.0/16\n' 172.29.77.0/24 10.213.77.0/24
expect_status "every candidate overlaps: exit 1" 1
expect_stdout "every candidate overlaps: nothing on stdout" ""

pick $'v6net fd00::/64\n' 172.29.77.0/24
expect_status "IPv6 taken network ignored: exit 0" 0
expect_stdout "IPv6 taken network ignored: first candidate picked" $'subnet=172.29.77.0/24\naddress=172.29.77.10'

pick $'a 172.29.77.128/25\n' 172.29.77.0/24 10.213.77.0/24
expect_stdout "taken network inside the candidate: second candidate picked" $'subnet=10.213.77.0/24\naddress=10.213.77.10'
expect_stderr "taken network inside the candidate: stderr names the network" "pick-subnet: 172.29.77.0/24 overlaps a (172.29.77.128/25)"

pick $'odd 172.29.77.23/24\n' 172.29.77.0/24 10.213.77.0/24
expect_status "taken network with host bits set: read as its network, exit 0" 0
expect_stdout "taken network with host bits set: second candidate picked" $'subnet=10.213.77.0/24\naddress=10.213.77.10'

pick $'\n\na 172.29.0.0/16\n\n' 172.29.77.0/24 10.213.77.0/24
expect_stdout "blank lines ignored: second candidate picked" $'subnet=10.213.77.0/24\naddress=10.213.77.10'

pick "" 
expect_status "no candidates: exit 2" 2

pick "" not-a-cidr
expect_status "invalid candidate CIDR: exit 2" 2

pick $'a 172.29.0.0/99\n' 172.29.77.0/24
expect_status "invalid taken CIDR: exit 2" 2

pick "" fd00::/64
expect_status "IPv6 candidate: exit 2" 2

if "$script" --help >"$stdout_file" 2>/dev/null; then
	if grep -q "Usage" "$stdout_file"; then echo "ok   --help: exit 0 with usage"; else fail "--help" "no usage text"; fi
else
	fail "--help" "exit status $?"
fi

if "$script" --bogus 172.29.77.0/24 >/dev/null 2>&1; then
	fail "bad option" "exit 0"
else
	if [ "$?" -eq 2 ]; then echo "ok   bad option: exit 2"; else fail "bad option" "want exit 2"; fi
fi

if "$script" --taken "$tmp_dir/does-not-exist" 172.29.77.0/24 >/dev/null 2>&1; then
	fail "unreadable file" "exit 0"
else
	if [ "$?" -eq 2 ]; then echo "ok   unreadable --taken file: exit 2"; else fail "unreadable --taken file" "want exit 2"; fi
fi

if [ "$(printf 'a 172.29.0.0/16\n' | "$script" 172.29.77.0/24 10.213.77.0/24 | head -1)" = "subnet=10.213.77.0/24" ]; then
	echo "ok   standard input when --taken is omitted"
else
	fail "standard input" "second candidate not picked"
fi

if [ "$failures" -ne 0 ]; then
	echo "$failures failure(s)" >&2
	exit 1
fi
