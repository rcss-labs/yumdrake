#!/usr/bin/env bash
# Runs the feature-test jobs of the demo (deploy/compose/demo/platform/jobs/features) for real and prints one line per check.
set -euo pipefail

usage() {
	cat <<'USAGE'
Usage: scripts/demo-new-features.sh [BASE_URL] [--only SECTION,...] [--floci URL] [--helper URL]

Runs every feature-test job against a demo started with scripts/demo-new-features-up.sh and prints one line per
check: PASS or FAIL, the feature, what was expected and what was observed. Prints SKIP for what cannot be tested here.
It can be run again at any time: every job leaves the demo in a state the next run starts from.

  BASE_URL   the web application and API (default http://localhost:18480)
  --only     run only these sections: files, expected-valid, run-job-files, run-job, inputs, health, allow-failure, when, afterwards, approval, retry, include, outputs, scale, run-task,
             lambda, events, lifecycle, promote, cf-origin, checkout, workflow, notify, log-check, triggers, cli
  --floci    the demo's local AWS (default http://localhost:18766)
  --helper   the helper's control port (default http://localhost:18481)

Needs python3 and the AWS CLI (it talks only to the demo's local AWS, never to a real account), and bin/yumdrake-validate (file checks) and
bin/yumdrake (command line checks); the script builds both (go build -o bin/yumdrake-validate ./cmd/yumdrake-validate;
cd cli && go build -o ../bin/yumdrake ./cmd/yumdrake). The whole run takes about 40 minutes (the trigger section
waits for a poll, the log-check section for two watch windows).

Exit codes: 0 every check passed, 1 a check failed, 2 usage error or a missing tool.
USAGE
}

base="http://localhost:18480"
pass_args=()
while [ $# -gt 0 ]; do
	case "$1" in
	-h | --help) usage; exit 0 ;;
	--only | --floci | --helper)
		[ $# -ge 2 ] || { usage >&2; exit 2; }
		pass_args+=("$1" "$2")
		shift 2
		;;
	-*) usage >&2; exit 2 ;;
	*) base="$1"; shift ;;
	esac
done

for tool in python3 aws; do
	command -v "$tool" >/dev/null 2>&1 || { echo "demo-new-features: $tool is required" >&2; exit 2; }
done
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# The file checks run this checkout's own yumdrake-validate and the command line checks its yumdrake: build them again so they are never older ones.
if command -v go >/dev/null 2>&1; then
	(cd "$here/.." && go build -o bin/yumdrake-validate ./cmd/yumdrake-validate) || { echo "demo-new-features: could not build bin/yumdrake-validate" >&2; exit 1; }
	(cd "$here/../cli" && go build -o ../bin/yumdrake ./cmd/yumdrake) || { echo "demo-new-features: could not build bin/yumdrake" >&2; exit 1; }
fi
exec python3 -I "$here/demo_new_features.py" "$base" ${pass_args[@]+"${pass_args[@]}"}
