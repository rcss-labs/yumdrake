#!/usr/bin/env bash
# Tests for cli/install.sh: its pure functions, and a full install from a local fake release (file:// URLs through
# the test-only YUMDRAKE_INSTALL_BASE_URL hook). Needs no network. Run: cli/install_test.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
installer="$here/install.sh"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
failures=0

pass() { echo "ok   $1"; }
fail() { echo "FAIL $1${2:+: $2}" >&2; failures=$((failures + 1)); }
expect_eq() { # NAME WANT GOT
	if [ "$2" = "$3" ]; then pass "$1"; else fail "$1" "want '$2', got '$3'"; fi
}

# --- Pure functions ---
# shellcheck source=install.sh
# shellcheck source=/dev/null
YUMDRAKE_INSTALL_SOURCED=1 source "$installer"

expect_eq "os linux" linux "$(normalize_os Linux)"
expect_eq "os darwin" darwin "$(normalize_os Darwin)"
expect_eq "arch x86_64" amd64 "$(normalize_arch x86_64)"
expect_eq "arch aarch64" arm64 "$(normalize_arch aarch64)"
expect_eq "arch arm64" arm64 "$(normalize_arch arm64)"
if normalize_os freebsd >/dev/null; then fail "os freebsd is rejected"; else pass "os freebsd is rejected"; fi
if normalize_arch riscv64 >/dev/null; then fail "arch riscv64 is rejected"; else pass "arch riscv64 is rejected"; fi

expect_eq "version cli-v0.1.0" cli-v0.1.0 "$(normalize_version cli-v0.1.0)"
expect_eq "version v0.1.0" cli-v0.1.0 "$(normalize_version v0.1.0)"
expect_eq "version 0.1.0" cli-v0.1.0 "$(normalize_version 0.1.0)"
expect_eq "version rc" cli-v1.2.3-rc.1 "$(normalize_version v1.2.3-rc.1)"
if normalize_version "latest; rm -rf /" >/dev/null; then fail "bad version is rejected"; else pass "bad version is rejected"; fi

# A sample of the releases list: newest first, with a server release, a draft and a pre-release in front.
cat >"$work/releases.json" <<'JSON'
[
  {"url": "https://api.github.com/repos/o/r/releases/9", "tag_name": "v0.9.0", "draft": false, "prerelease": false, "assets": []},
  {"url": "https://api.github.com/repos/o/r/releases/8", "tag_name": "cli-v0.3.0", "draft": true, "prerelease": false, "assets": []},
  {"url": "https://api.github.com/repos/o/r/releases/7", "tag_name": "cli-v0.3.0-rc.1", "draft": false, "prerelease": true, "assets": []},
  {
    "url": "https://api.github.com/repos/o/r/releases/6",
    "author": {"login": "someone", "type": "User"},
    "tag_name": "cli-v0.2.0",
    "name": "yumdrake CLI v0.2.0",
    "draft": false,
    "prerelease": false,
    "assets": [{"url": "https://api.github.com/repos/o/r/releases/assets/61", "name": "checksums.txt"},
               {"url": "https://api.github.com/repos/o/r/releases/assets/62", "name": "yumdrake_linux_amd64.tar.gz"}]
  },
  {"url": "https://api.github.com/repos/o/r/releases/5", "tag_name": "cli-v0.1.0", "draft": false, "prerelease": false, "assets": []}
]
JSON
expect_eq "newest cli tag skips server, draft and pre-release" cli-v0.2.0 "$(newest_cli_tag <"$work/releases.json")"
expect_eq "no cli release" "" "$(printf '[{"tag_name": "v1.0.0", "draft": false, "prerelease": false}]' | newest_cli_tag)"
expect_eq "asset id" 62 "$(asset_id yumdrake_linux_amd64.tar.gz <"$work/releases.json")"
expect_eq "asset id for a missing file" "" "$(asset_id nothing.tar.gz <"$work/releases.json")"

# --- Checksums ---
printf 'payload' >"$work/file.tar.gz"
if command -v sha256sum >/dev/null 2>&1; then good="$(sha256sum "$work/file.tar.gz" | awk '{print $1}')"; else good="$(shasum -a 256 "$work/file.tar.gz" | awk '{print $1}')"; fi
printf '%s  file.tar.gz\n' "$good" >"$work/sums-good.txt"
printf '%s  file.tar.gz\n' "0000000000000000000000000000000000000000000000000000000000000000" >"$work/sums-bad.txt"
if verify_checksum "$work/file.tar.gz" file.tar.gz "$work/sums-good.txt"; then pass "checksum match"; else fail "checksum match"; fi
if verify_checksum "$work/file.tar.gz" file.tar.gz "$work/sums-bad.txt"; then fail "checksum mismatch is refused"; else pass "checksum mismatch is refused"; fi
if verify_checksum "$work/file.tar.gz" other.tar.gz "$work/sums-good.txt"; then fail "unlisted file is refused"; else pass "unlisted file is refused"; fi

# --- Full runs against a local fake release ---
base="$work/release"
mkdir -p "$base/cli-v0.2.0"
cp "$work/releases.json" "$base/releases.json"
for platform in linux_amd64 linux_arm64 darwin_amd64 darwin_arm64; do
	stage="$work/stage/yumdrake_$platform"
	mkdir -p "$stage"
	printf '#!/bin/sh\necho "yumdrake version v0.2.0 (fake %s)"\n' "$platform" >"$stage/yumdrake"
	chmod 755 "$stage/yumdrake"
	tar -C "$work/stage" -czf "$base/cli-v0.2.0/yumdrake_$platform.tar.gz" "yumdrake_$platform"
done
(
	cd "$base/cli-v0.2.0"
	if command -v sha256sum >/dev/null 2>&1; then sha256sum yumdrake_*; else shasum -a 256 yumdrake_*; fi >checksums.txt
)

run_install() { # args...; env YUMDRAKE_INSTALL_BASE_URL is set here
	env -u GITHUB_TOKEN -u GH_TOKEN YUMDRAKE_INSTALL_BASE_URL="file://$base" "$installer" "$@"
}

target="$work/bin"
if out="$(run_install --dir "$target" --os linux --arch amd64 2>&1)"; then
	expect_eq "installed binary runs" "yumdrake version v0.2.0 (fake linux_amd64)" "$("$target/yumdrake" version)"
	case "$out" in *"yumdrake configure"*) pass "next step is printed" ;; *) fail "next step is printed" "$out" ;; esac
	case "$out" in *"cli-v0.2.0"*) pass "default picks the newest cli release" ;; *) fail "default picks the newest cli release" "$out" ;; esac
else
	fail "install from a fake release" "$out"
fi
if [ -z "$(find "$target" -name '.yumdrake.new.*')" ]; then pass "no temporary file left"; else fail "no temporary file left"; fi

rm -rf "$target"
if run_install --dir "$target" --os darwin --arch arm64 --version 0.2.0 >/dev/null 2>&1 && [ "$("$target/yumdrake" version)" = "yumdrake version v0.2.0 (fake darwin_arm64)" ]; then pass "pinned version and --os/--arch"; else fail "pinned version and --os/--arch"; fi

# A tampered archive must not replace an installed binary.
cp "$base/cli-v0.2.0/yumdrake_linux_arm64.tar.gz" "$work/arm64.good"
printf 'tampered' >>"$base/cli-v0.2.0/yumdrake_linux_arm64.tar.gz"
before="$("$target/yumdrake" version)"
status=0
run_install --dir "$target" --os linux --arch arm64 >/dev/null 2>&1 || status=$?
expect_eq "tampered archive exits 6" 6 "$status"
expect_eq "tampered archive leaves the old binary" "$before" "$("$target/yumdrake" version)"
cp "$work/arm64.good" "$base/cli-v0.2.0/yumdrake_linux_arm64.tar.gz"

status=0
run_install --dir "$target" --os windows --arch amd64 >/dev/null 2>&1 || status=$?
expect_eq "unsupported os exits 3" 3 "$status"
status=0
run_install --dir "$target" --os linux --arch riscv64 >/dev/null 2>&1 || status=$?
expect_eq "unsupported arch exits 3" 3 "$status"
status=0
run_install --version nonsense >/dev/null 2>&1 || status=$?
expect_eq "bad version exits 2" 2 "$status"
status=0
run_install --bogus >/dev/null 2>&1 || status=$?
expect_eq "unknown option exits 2" 2 "$status"
status=0
run_install --dir "$target" --os linux --arch amd64 --version 9.9.9 >/dev/null 2>&1 || status=$?
expect_eq "missing release exits 5" 5 "$status"
if "$installer" --help | grep -q -- '--version'; then pass "help text"; else fail "help text"; fi

if [ "$failures" -ne 0 ]; then
	echo "$failures failure(s)" >&2
	exit 1
fi
