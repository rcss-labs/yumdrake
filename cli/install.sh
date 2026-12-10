#!/usr/bin/env bash
# Installs the yumdrake command-line client from a GitHub release. Run with --help for the options.
set -euo pipefail

DEFAULT_REPO="rcss-labs/yumdrake"

# Exit codes.
EX_USAGE=2
EX_UNSUPPORTED=3
EX_MISSING_TOOL=4
EX_DOWNLOAD=5
EX_CHECKSUM=6
EX_INSTALL=7

usage() {
	cat <<'USAGE'
Install the yumdrake command-line client (the client only, not the server).

Usage:
  install.sh [options]
  curl -fsSL https://raw.githubusercontent.com/rcss-labs/yumdrake/main/cli/install.sh | bash -s -- [options]

Options:
  --version VERSION  Release to install: cli-v0.1.0, v0.1.0 or 0.1.0. Default: the newest release whose tag
                     starts with cli-v (pre-releases are skipped; name one with --version).
  --os OS            linux or darwin. Default: this machine's.
  --arch ARCH        amd64 or arm64 (x86_64 and aarch64 are accepted). Default: this machine's.
  --dir DIR          Install directory. Default: /usr/local/bin if you can write to it, else $HOME/.local/bin
                     (created if missing). The script never runs sudo; if DIR is not writable it prints the
                     command to run instead.
  --repo OWNER/NAME  Repository to download from. Default: rcss-labs/yumdrake, or $YUMDRAKE_REPO.
  -h, --help         Show this text.

Private repositories: set GITHUB_TOKEN (or GH_TOKEN) to a token that can read the repository; the script sends it
to the GitHub API as a header and never prints it. Without a token, an authenticated gh (GitHub CLI) is used if
installed. Otherwise the public URLs are used.

The download is checked against the release's checksums.txt before anything is installed.

Exit codes: 0 installed, 2 usage error, 3 platform not supported, 4 a needed tool is missing, 5 download or
GitHub API failure, 6 checksum mismatch, 7 could not install into the directory.
USAGE
}

die() {
	local code="$1"
	shift
	echo "error: $*" >&2
	exit "$code"
}

# --- Pure helpers (tested by cli/install_test.sh) ---

# normalize_os NAME: prints linux or darwin.
normalize_os() {
	case "$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')" in
	linux) echo linux ;;
	darwin | macos) echo darwin ;;
	*) return 1 ;;
	esac
}

# normalize_arch NAME: prints amd64 or arm64.
normalize_arch() {
	case "$(printf '%s' "$1" | tr '[:upper:]' '[:lower:]')" in
	x86_64 | amd64 | x64) echo amd64 ;;
	aarch64 | arm64) echo arm64 ;;
	*) return 1 ;;
	esac
}

# normalize_version V: cli-v1.2.3, v1.2.3 and 1.2.3 all print the tag cli-v1.2.3.
normalize_version() {
	local v="$1"
	v="${v#cli-}"
	v="${v#v}"
	if ! [[ "$v" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]]; then
		return 1
	fi
	echo "cli-v$v"
}

# newest_cli_tag: reads the GitHub releases list (JSON) on standard input and prints the tag of the first
# (the API lists newest first) release whose tag starts with cli-v and that is neither a draft nor a
# pre-release. Needs no jq: the JSON is split into one key per line.
newest_cli_tag() {
	tr ',{}' '\n\n\n' | awk '
		/"tag_name"[[:space:]]*:/ { tag = $0; sub(/.*"tag_name"[[:space:]]*:[[:space:]]*"/, "", tag); sub(/".*/, "", tag); skip = 0 }
		/"draft"[[:space:]]*:[[:space:]]*true/ { skip = 1 }
		/"prerelease"[[:space:]]*:/ {
			if ($0 !~ /true/ && !skip && tag ~ /^cli-v[0-9]/) { print tag; exit }
			tag = ""
		}'
}

# asset_id NAME: reads one release (JSON) on standard input and prints the API id of the asset called NAME.
asset_id() {
	tr ',{}' '\n\n\n' | awk -v want="$1" '
		/"url"[[:space:]]*:[[:space:]]*".*\/releases\/assets\// { id = $0; sub(/.*\/releases\/assets\//, "", id); sub(/".*/, "", id) }
		/"name"[[:space:]]*:/ { n = $0; sub(/.*"name"[[:space:]]*:[[:space:]]*"/, "", n); sub(/".*/, "", n); if (n == want && id != "") { print id; exit } }'
}

sha256_tool=""
detect_sha256_tool() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256_tool="sha256sum"
	elif command -v shasum >/dev/null 2>&1; then
		sha256_tool="shasum -a 256"
	else
		return 1
	fi
}

# verify_checksum FILE NAME CHECKSUMS_FILE: succeeds only if CHECKSUMS_FILE lists NAME and FILE's SHA-256 matches.
verify_checksum() {
	local file="$1" name="$2" sums="$3" expected actual
	expected="$(awk -v n="$name" '$2 == n || $2 == "*" n { print $1; exit }' "$sums")"
	[ -n "$expected" ] || return 2
	[ -n "$sha256_tool" ] || detect_sha256_tool || return 3
	# shellcheck disable=SC2086 # $sha256_tool is "shasum -a 256" on purpose
	actual="$($sha256_tool "$file" | awk '{ print $1 }')"
	[ "$actual" = "$expected" ]
}

# --- Network ---

TOKEN=""
USE_GH=0
FETCH_CODE=""

# fetch URL OUT [ACCEPT]: GET URL into OUT. Returns 0 on success; otherwise sets FETCH_CODE (the HTTP status, or
# 000). The token goes in a curl config read from a pipe, so it never appears in a URL or in the process list.
fetch() {
	local url="$1" out="$2" accept="${3:-}" rc=0
	local -a args=(-sSL --retry 3 --retry-delay 2 --connect-timeout 15 -o "$out" -w '%{http_code}')
	[ -n "$accept" ] && args+=(-H "Accept: $accept")
	if [ -n "$TOKEN" ]; then
		FETCH_CODE="$(curl "${args[@]}" -K <(printf 'header = "Authorization: Bearer %s"\n' "$TOKEN") "$url")" || rc=$?
	else
		FETCH_CODE="$(curl "${args[@]}" "$url")" || rc=$?
	fi
	[ "$rc" -eq 0 ] || { FETCH_CODE="000"; return 1; }
	case "$FETCH_CODE" in
	2?? | 000) return 0 ;; # 000 is what curl reports for file:// URLs
	*) return 1 ;;
	esac
}

explain_fetch_failure() {
	local what="$1"
	case "$FETCH_CODE" in
	403 | 429) die "$EX_DOWNLOAD" "GitHub refused $what (HTTP $FETCH_CODE), most likely the API rate limit for unauthenticated requests. Name the release with --version cli-vX.Y.Z (that skips the API listing), or set GITHUB_TOKEN to a GitHub token and run again." ;;
	401) die "$EX_DOWNLOAD" "GitHub rejected the token (HTTP 401) while fetching $what. Check GITHUB_TOKEN or GH_TOKEN." ;;
	404) die "$EX_DOWNLOAD" "Not found: $what (HTTP 404). Check --version and --repo. For a private repository, set GITHUB_TOKEN to a token that can read it." ;;
	*) die "$EX_DOWNLOAD" "Could not fetch $what (HTTP $FETCH_CODE). Check your network connection and try again." ;;
	esac
}

# find_latest_tag: prints the newest cli-v tag.
find_latest_tag() {
	local json tag
	json="$WORK/releases.json"
	if [ -n "${YUMDRAKE_INSTALL_BASE_URL:-}" ]; then
		fetch "$YUMDRAKE_INSTALL_BASE_URL/releases.json" "$json" || explain_fetch_failure "the release list"
	elif [ "$USE_GH" -eq 1 ]; then
		gh api "repos/$REPO/releases?per_page=100" >"$json" || die "$EX_DOWNLOAD" "gh could not list the releases of $REPO."
	else
		fetch "https://api.github.com/repos/$REPO/releases?per_page=100" "$json" "application/vnd.github+json" || explain_fetch_failure "the release list of $REPO"
	fi
	tag="$(newest_cli_tag <"$json")"
	[ -n "$tag" ] || die "$EX_DOWNLOAD" "No CLI release (a tag starting with cli-v) found among the latest 100 releases of $REPO. Name one with --version cli-vX.Y.Z."
	echo "$tag"
}

# download_asset TAG NAME DEST
download_asset() {
	local tag="$1" name="$2" dest="$3" meta id
	if [ -n "${YUMDRAKE_INSTALL_BASE_URL:-}" ]; then
		fetch "$YUMDRAKE_INSTALL_BASE_URL/$tag/$name" "$dest" || explain_fetch_failure "$name"
	elif [ -n "$TOKEN" ]; then
		meta="$WORK/release-$tag.json"
		fetch "https://api.github.com/repos/$REPO/releases/tags/$tag" "$meta" "application/vnd.github+json" || explain_fetch_failure "the release $tag of $REPO"
		id="$(asset_id "$name" <"$meta")"
		[ -n "$id" ] || die "$EX_DOWNLOAD" "The release $tag of $REPO has no file named $name (is $tag a CLI release, and does it include this platform?)."
		fetch "https://api.github.com/repos/$REPO/releases/assets/$id" "$dest" "application/octet-stream" || explain_fetch_failure "$name"
	elif [ "$USE_GH" -eq 1 ]; then
		gh release download "$tag" --repo "$REPO" --pattern "$name" --dir "$(dirname "$dest")" --clobber >/dev/null ||
			die "$EX_DOWNLOAD" "gh could not download $name from $tag of $REPO."
	else
		fetch "https://github.com/$REPO/releases/download/$tag/$name" "$dest" || explain_fetch_failure "$name from $tag of $REPO"
	fi
}

# --- Main ---

WORK=""
REPO=""

main() {
	local version="" os="" arch="" dir="" tag archive installed

	REPO="${YUMDRAKE_REPO:-$DEFAULT_REPO}"
	while [ "$#" -gt 0 ]; do
		case "$1" in
		-h | --help) usage; exit 0 ;;
		--version | --os | --arch | --dir | --repo)
			[ "$#" -ge 2 ] || { usage >&2; die "$EX_USAGE" "$1 needs a value."; }
			case "$1" in
			--version) version="$2" ;;
			--os) os="$2" ;;
			--arch) arch="$2" ;;
			--dir) dir="$2" ;;
			--repo) REPO="$2" ;;
			esac
			shift 2
			;;
		*) usage >&2; die "$EX_USAGE" "Unknown option: $1" ;;
		esac
	done

	[[ "$REPO" =~ ^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$ ]] || die "$EX_USAGE" "--repo must look like owner/name, got: $REPO"

	if [ -z "$os" ]; then os="$(uname -s)"; fi
	if [ -z "$arch" ]; then arch="$(uname -m)"; fi
	os="$(normalize_os "$os")" || die "$EX_UNSUPPORTED" "Operating system not supported: $os. Builds exist for linux and darwin (macOS). Use --os to choose one."
	arch="$(normalize_arch "$arch")" || die "$EX_UNSUPPORTED" "CPU architecture not supported: $arch. Builds exist for amd64 (x86_64) and arm64 (aarch64). Use --arch to choose one."

	if [ -n "$version" ]; then
		tag="$(normalize_version "$version")" || die "$EX_USAGE" "Not a version: $version. Use cli-v0.1.0, v0.1.0 or 0.1.0."
	fi

	command -v curl >/dev/null 2>&1 || die "$EX_MISSING_TOOL" "curl is required and was not found. Install curl and run this again."
	command -v tar >/dev/null 2>&1 || die "$EX_MISSING_TOOL" "tar is required and was not found."
	detect_sha256_tool || die "$EX_MISSING_TOOL" "Neither sha256sum nor shasum was found, so the download cannot be verified. Install one of them; this script will not install an unverified file."

	TOKEN="${GITHUB_TOKEN:-${GH_TOKEN:-}}"
	if [ -z "$TOKEN" ] && [ -z "${YUMDRAKE_INSTALL_BASE_URL:-}" ] && command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; then
		USE_GH=1
	fi

	if [ -z "$dir" ]; then
		if [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then
			dir="/usr/local/bin"
		else
			dir="${HOME:?HOME is not set; pass --dir}/.local/bin"
		fi
	fi
	mkdir -p "$dir" 2>/dev/null || true
	if [ ! -d "$dir" ] || [ ! -w "$dir" ]; then
		die "$EX_INSTALL" "Cannot write to $dir. Choose another directory with --dir, or run this script as a user who can write there (for example: curl -fsSL <script url> | sudo bash -s -- --dir $dir)."
	fi

	WORK="$(mktemp -d)"
	trap 'rm -rf "$WORK"' EXIT

	if [ -z "${tag:-}" ]; then
		tag="$(find_latest_tag)"
	fi
	archive="yumdrake_${os}_${arch}.tar.gz"
	echo "Installing yumdrake from $REPO, release $tag ($os/$arch)."

	download_asset "$tag" "$archive" "$WORK/$archive"
	download_asset "$tag" "checksums.txt" "$WORK/checksums.txt"

	local rc=0
	verify_checksum "$WORK/$archive" "$archive" "$WORK/checksums.txt" || rc=$?
	case "$rc" in
	0) echo "Checksum OK." ;;
	2) die "$EX_CHECKSUM" "checksums.txt does not list $archive; refusing to install." ;;
	*) die "$EX_CHECKSUM" "Checksum of $archive does not match checksums.txt; refusing to install. Try again; if it keeps failing, do not use this download." ;;
	esac

	mkdir "$WORK/extract"
	tar -xzf "$WORK/$archive" -C "$WORK/extract" || die "$EX_INSTALL" "Could not unpack $archive."
	installed="$WORK/extract/yumdrake_${os}_${arch}/yumdrake"
	[ -f "$installed" ] || die "$EX_INSTALL" "$archive does not contain yumdrake_${os}_${arch}/yumdrake."

	# Copy next to the target, then rename: an existing yumdrake is never left half-written.
	cp "$installed" "$dir/.yumdrake.new.$$" || die "$EX_INSTALL" "Could not write to $dir."
	chmod 755 "$dir/.yumdrake.new.$$"
	mv -f "$dir/.yumdrake.new.$$" "$dir/yumdrake" || { rm -f "$dir/.yumdrake.new.$$"; die "$EX_INSTALL" "Could not replace $dir/yumdrake."; }

	echo "Installed $dir/yumdrake"
	"$dir/yumdrake" version || echo "warning: $dir/yumdrake was installed but could not be run on this machine (wrong --os or --arch?)." >&2
	case ":$PATH:" in
	*":$dir:"*) ;;
	*) echo "Note: $dir is not on your PATH. Add it, for example: export PATH=\"$dir:\$PATH\"" ;;
	esac
	echo "Next: run 'yumdrake configure' to set the server and sign in."
}

# YUMDRAKE_INSTALL_SOURCED is for cli/install_test.sh only: it loads the functions without running the installer.
# So is YUMDRAKE_INSTALL_BASE_URL: with it set, the release list is read from $BASE/releases.json and each file
# from $BASE/<tag>/<file> (file:// URLs work), and no GitHub API, token or gh is used.
if [ -z "${YUMDRAKE_INSTALL_SOURCED:-}" ]; then
	main "$@"
fi
