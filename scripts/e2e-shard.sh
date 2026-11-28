#!/usr/bin/env bash
# Runs one shard of the Floci end-to-end tests (test/e2e), or checks the shards.
#
# The explicit shards below are balanced by measured duration. Every other test
# falls into the last shard ("rest"), so a new test is never in no shard and
# never in two. `check` also fails when an explicit name no longer exists.
set -euo pipefail

usage() {
  cat <<'USAGE'
Usage: scripts/e2e-shard.sh run SHARD   run one shard (needs Floci, see make dev-up)
       scripts/e2e-shard.sh check       fail unless every e2e test is in exactly one shard
       scripts/e2e-shard.sh list SHARD  print the tests of a shard
Shards: deploy, cli-plan, slow-floci, rest
USAGE
}

TAGS="e2e floci"
# The Floci tests skip themselves (and fail) without the endpoint.
export YUMDRAKE_TEST_AWS_ENDPOINT="${YUMDRAKE_TEST_AWS_ENDPOINT:-http://localhost:4577}"

# Explicit shard members, space separated. Keep "rest" implicit.
SHARD_deploy="TestDeployEndToEnd TestRunnerKilledAfterRegisterAdoptsRevision TestCrashingVersionFailsThatServiceOnly TestConfigWriteDeniedHalfway TestRestoreEndToEnd TestInventoryAndJobFlowEndToEnd"
SHARD_cli_plan="TestCLIEndToEnd TestSecondRunOnSameServiceWaits TestPlanShowsRealStateAndDiff TestPinnedInputsSurviveLaterChanges TestHandDeployInvalidatesRun TestProdWithoutVersionBranchFailsPreflight TestDevFallsBackToDevBranchAndSaysSo TestOrchestratorNeverSeesConfigContents TestObjectOnBucketMatcher"
SHARD_slow_floci="TestFreezeBlocksStartThenReleasesOnFloci TestSlackOutageDoesNotAffectRunsOnFloci TestVisibilityAfterTwoRunsAndAStoppedRunner TestCheckAgainAfterUnknownFinishes TestCancelDuringRollout"

all_tests() {
  go test -tags "$TAGS" -list '^Test' ./test/e2e/ | grep '^Test' | sort
}

members() {
  case "$1" in
    deploy) tr ' ' '\n' <<<"$SHARD_deploy" ;;
    slow-floci) tr ' ' '\n' <<<"$SHARD_slow_floci" ;;
    cli-plan) tr ' ' '\n' <<<"$SHARD_cli_plan" ;;
    rest)
      comm -23 <(all_tests) <({ tr ' ' '\n' <<<"$SHARD_deploy"; tr ' ' '\n' <<<"$SHARD_cli_plan"; tr ' ' '\n' <<<"$SHARD_slow_floci"; } | sort) ;;
    *) usage >&2; exit 2 ;;
  esac | sort
}

case "${1:-}" in
  list)
    members "${2:-}" ;;
  run)
    shard="${2:-}"
    tests="$(members "$shard")"
    [ -n "$tests" ] || { echo "shard $shard has no tests" >&2; exit 1; }
    regex="^($(paste -sd'|' <<<"$tests"))\$"
    echo "shard $shard: $(wc -l <<<"$tests") tests"
    exec go test -race -v -tags "$TAGS" -timeout 45m -run "$regex" ./test/e2e/ ;;
  check)
    missing="$(comm -13 <(all_tests) <({ tr ' ' '\n' <<<"$SHARD_deploy"; tr ' ' '\n' <<<"$SHARD_cli_plan"; tr ' ' '\n' <<<"$SHARD_slow_floci"; } | sort))"
    if [ -n "$missing" ]; then
      echo "explicit shard members that are not tests:" >&2; echo "$missing" >&2; exit 1
    fi
    dups="$({ tr ' ' '\n' <<<"$SHARD_deploy"; tr ' ' '\n' <<<"$SHARD_cli_plan"; tr ' ' '\n' <<<"$SHARD_slow_floci"; } | sort | uniq -d)"
    if [ -n "$dups" ]; then
      echo "tests in two shards:" >&2; echo "$dups" >&2; exit 1
    fi
    union="$({ members deploy; members cli-plan; members slow-floci; members rest; } | sort)"
    if [ "$union" != "$(all_tests)" ]; then
      echo "the shards do not cover every test exactly once" >&2; exit 1
    fi
    echo "ok: $(all_tests | wc -l) tests, each in exactly one shard" ;;
  *) usage >&2; exit 2 ;;
esac
