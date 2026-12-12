#!/usr/bin/env bash
# Proves that `yumdrake-orchestrator backup-check` accepts a good backup, rejects a broken one and leaves nothing behind.
set -euo pipefail

usage() {
	cat <<'USAGE'
Usage:
  scripts/backup-check-ci.sh BINARY
  scripts/backup-check-ci.sh -h | --help

BINARY is the yumdrake-orchestrator executable to test. It runs inside the PostgreSQL image, so it must be a
Linux build for the machine's CPU, made with CGO_ENABLED=0, for example:
  CGO_ENABLED=0 go build -trimpath -o bin/yumdrake-orchestrator ./cmd/orchestrator
(on a Mac, add GOOS=linux and GOARCH=arm64 or amd64 to match Docker).

Needs Docker and a reachable PostgreSQL server. What it does:
  1. creates a source database yumdrake_backup_src_<hex> on the server and migrates it with BINARY migrate;
  2. loads scripts/testdata/backup-check-seed.sql into it;
  3. dumps it with pg_dump -Fc;
  4. checks the expectations below, each printed as a PASS or FAIL line:
     1. backup-check on the dump exits 0 and prints "backup check passed";
     2. backup-check on a copy of the dump cut to half its size exits 3 (restore failed);
     3. no yumdrake_backup_check_% database exists afterwards that did not exist before.
On exit it drops the source database and removes its temporary directory. No Slack webhook is ever given to the
runs, and the migrate and backup-check runs use only public development keys.

Environment:
  YUMDRAKE_TEST_DATABASE_URL  required. A superuser URL of the server, for example
                              postgres://yumdrake:yumdrake@localhost:5432/yumdrake?sslmode=disable
  PG_IMAGE                    the image the tools run in (default postgres:19.0-alpine3.24, as compose.yaml and ci.yml)
  PG_DOCKER_HOST              the host name the containers use to reach the server when it differs from the one in
                              the URL; needed where "localhost" inside a container is not the machine's, such as
                              host.docker.internal under Docker Desktop (default: the host of the URL)

Exit codes: 0 every expectation held, 1 an expectation failed, 2 usage error, 3 setup failed.
USAGE
}

fail_usage() {
	echo "backup-check-ci: $1" >&2
	usage >&2
	exit 2
}

case "${1:-}" in
-h | --help)
	usage
	exit 0
	;;
esac
[ "$#" -eq 1 ] || fail_usage "exactly one argument, BINARY, is required"
binary="$1"
[ -f "$binary" ] && [ -x "$binary" ] || fail_usage "BINARY $binary is not an executable file"
binary="$(cd "$(dirname "$binary")" && pwd)/$(basename "$binary")"
[ -n "${YUMDRAKE_TEST_DATABASE_URL:-}" ] || fail_usage "YUMDRAKE_TEST_DATABASE_URL is required"

setup_failed() {
	echo "backup-check-ci: setup failed: $1" >&2
	exit 3
}

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
seed_file="$repo_root/scripts/testdata/backup-check-seed.sql"
[ -f "$seed_file" ] || setup_failed "the seed $seed_file is missing"
command -v docker >/dev/null || setup_failed "docker is not installed"

pg_image="${PG_IMAGE:-postgres:19.0-alpine3.24}"

# postgres://USER[:PASSWORD]@HOST[:PORT]/DATABASE[?QUERY]
url_pattern='^postgres(ql)?://([^:@/]+)(:([^@]*))?@([^:/?]+)(:([0-9]+))?(/([^?]*))?(\?(.*))?$'
[[ "$YUMDRAKE_TEST_DATABASE_URL" =~ $url_pattern ]] || setup_failed "YUMDRAKE_TEST_DATABASE_URL is not a postgres:// URL with a user and host"
db_user="${BASH_REMATCH[2]}"
db_password="${BASH_REMATCH[4]}"
db_host="${BASH_REMATCH[5]}"
db_port="${BASH_REMATCH[7]:-5432}"
db_query="${BASH_REMATCH[11]}"
container_host="${PG_DOCKER_HOST:-$db_host}"
query_suffix=""
[ -z "$db_query" ] || query_suffix="?$db_query"

# URLs as the containers see them; the password never appears in them, only in the environment.
server_url="postgres://$db_user@$container_host:$db_port/postgres$query_suffix"
suffix="$(head -c 6 /dev/urandom | od -An -tx1 | tr -d ' \n')"
source_db="yumdrake_backup_src_$suffix"
source_url="postgres://$db_user@$container_host:$db_port/$source_db$query_suffix"

work_dir="$(mktemp -d)"
source_created=false

export PGPASSWORD="$db_password"
# Public development keys (the same ones compose.yaml uses): the migrate subcommand loads the orchestrator's
# configuration and refuses to start without them. They protect nothing.
export YUMDRAKE_ENV=dev
export YUMDRAKE_PUBLIC_URL=http://localhost:8080
export YUMDRAKE_LOCAL_SECRET_KEY=ZGV2LW9ubHktaW5zZWN1cmUta2V5LTMyLWJ5dGVzISE=
export YUMDRAKE_LOCAL_SHARED_SECRET_KEY=eXVtZHJha2UtZGVtby1zaGFyZWQtbm90LXNlY3JldCE=
export YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY=+lIEdAnKRDTXe/f0gHRr39gf/BoDaPXSx2/DGkMvPTU=
# The password travels in the environment: docker run -e NAME takes the value from here.
export YUMDRAKE_BACKUP_CHECK_DATABASE_PASSWORD="$db_password"
export YUMDRAKE_MIGRATE_DATABASE_PASSWORD="$db_password"
# No webhook, whatever the caller's environment holds.
unset YUMDRAKE_BACKUP_CHECK_SLACK_WEBHOOK_URL

cleanup() {
	local status=$?
	trap - EXIT
	if [ "$source_created" = true ]; then
		psql_server -d postgres -c "DROP DATABASE IF EXISTS $source_db WITH (FORCE)" >/dev/null 2>&1 ||
			echo "backup-check-ci: could not drop $source_db; drop it by hand" >&2
	fi
	rm -rf "$work_dir"
	exit "$status"
}

# in_image runs a command in the PostgreSQL image next to the server, with the work directory and the binary mounted.
in_image() {
	docker run --rm --network host --user "$(id -u):$(id -g)" \
		-v "$work_dir:/work" -v "$binary:/yumdrake-orchestrator:ro" \
		-e PGPASSWORD -e YUMDRAKE_ENV -e YUMDRAKE_PUBLIC_URL -e YUMDRAKE_LOCAL_SECRET_KEY \
		-e YUMDRAKE_LOCAL_SHARED_SECRET_KEY -e YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY \
		-e YUMDRAKE_BACKUP_CHECK_DATABASE_PASSWORD -e YUMDRAKE_MIGRATE_DATABASE_PASSWORD \
		-e YUMDRAKE_BACKUP_CHECK_DATABASE_URL -e YUMDRAKE_DATABASE_URL \
		"$pg_image" "$@"
}
trap cleanup EXIT

# psql and pg_dump options for a server URL given by parts, not as an argument that would carry the password.
psql_server() {
	in_image psql -X -q -v ON_ERROR_STOP=1 -h "$container_host" -p "$db_port" -U "$db_user" "$@"
}
pg_dump_server() {
	in_image pg_dump -h "$container_host" -p "$db_port" -U "$db_user" "$@"
}

list_check_databases() {
	psql_server -d postgres -At \
		-c "SELECT datname FROM pg_database WHERE datname LIKE 'yumdrake\_backup\_check\_%' ESCAPE '\' ORDER BY 1"
}

echo "backup-check-ci: image $pg_image, server $container_host:$db_port, source database $source_db"

before_list="$work_dir/databases-before.txt"
list_check_databases >"$before_list" || setup_failed "cannot reach the server with YUMDRAKE_TEST_DATABASE_URL"

psql_server -d postgres -c "CREATE DATABASE $source_db" || setup_failed "cannot create $source_db"
source_created=true

YUMDRAKE_DATABASE_URL="$source_url" in_image /yumdrake-orchestrator migrate ||
	setup_failed "migrate failed (is BINARY a CGO_ENABLED=0 Linux build for this CPU?)"
cp "$seed_file" "$work_dir/seed.sql"
psql_server -d "$source_db" -f /work/seed.sql || setup_failed "the seed failed"
pg_dump_server -Fc -d "$source_db" -f /work/backup.dump || setup_failed "pg_dump failed"
dump_size="$(wc -c <"$work_dir/backup.dump")"
[ "$dump_size" -gt 1 ] || setup_failed "the dump is empty"
head -c "$((dump_size / 2))" "$work_dir/backup.dump" >"$work_dir/truncated.dump"

failures=0
report() { # report NAME STATUS DETAIL
	if [ "$2" = ok ]; then
		echo "PASS: $1 ($3)"
	else
		echo "FAIL: $1 ($3)"
		failures=$((failures + 1))
	fi
}

# run_check DUMP OUTPUT_FILE: runs backup-check, saves its output, prints the exit code.
run_check() {
	local code=0
	YUMDRAKE_BACKUP_CHECK_DATABASE_URL="$server_url" YUMDRAKE_DATABASE_URL="$source_url" \
		in_image /yumdrake-orchestrator backup-check --dump "$1" >"$2" 2>&1 || code=$?
	echo "$code"
}

good_code="$(run_check /work/backup.dump "$work_dir/good.out")"
if [ "$good_code" = 0 ] && grep -q "backup check passed" "$work_dir/good.out"; then
	report "1 a good dump passes" ok "exit 0, backup check passed"
else
	report "1 a good dump passes" fail "exit $good_code"
	sed 's/^/  | /' "$work_dir/good.out"
fi

truncated_code="$(run_check /work/truncated.dump "$work_dir/truncated.out")"
if [ "$truncated_code" = 3 ]; then
	report "2 a truncated dump is refused" ok "exit 3"
else
	report "2 a truncated dump is refused" fail "exit $truncated_code, want 3"
	sed 's/^/  | /' "$work_dir/truncated.out"
fi

after_list="$work_dir/databases-after.txt"
if list_check_databases >"$after_list"; then
	leftovers="$(comm -13 "$before_list" "$after_list" | tr '\n' ' ')"
	if [ -z "$leftovers" ]; then
		report "3 no scratch database is left" ok "none new"
	else
		report "3 no scratch database is left" fail "left: $leftovers"
	fi
else
	report "3 no scratch database is left" fail "could not list the databases"
fi

if [ "$failures" -gt 0 ]; then
	echo "backup-check-ci: $failures expectation(s) failed" >&2
	exit 1
fi
echo "backup-check-ci: all expectations held"
