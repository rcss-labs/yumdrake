#!/usr/bin/env bash
# Compose check: runs the production Compose setup (deploy/compose) for real.
set -euo pipefail

usage() {
	cat <<'USAGE'
Usage: scripts/compose-check.sh [-h]

Builds the orchestrator and runner images locally (as `make images` does,
tagged yumdrake-check/yumdrake-*:check) and the Caddy front, writes a throwaway
.env with generated secrets (never printed) and runs deploy/compose under its
own Compose project (yumdrake-compose-check). Only that project is ever torn
down; the development stack and other projects are never touched.

Plain mode (compose.yaml only, public URL http://localhost:<port>; the
assistant profile is on through COMPOSE_PROFILES in the throwaway .env):
  - the stack comes up healthy, the assistant included
  - an admin is created through `create-admin` (password on stdin)
  - the admin signs in through the API, the assistant reports available and
    /readyz reports ok
  - / serves the web application (200, text/html, the root element, X-Frame-Options: DENY)
    and the runner registers no fake steps
  - only the orchestrator publishes a port
  - `down` (volumes kept) and `up` again: the same admin still signs in
TLS mode (compose.yaml + compose.tls.yaml, host name localhost, Caddy's
internal CA):
  - /readyz and the sign-in page answer over HTTPS (verified against Caddy's
    own root certificate)
  - only caddy publishes ports; the orchestrator publishes none
  - when 172.29.77.0/24 overlaps a Docker network on this host, TLS mode moves to a
    free subnet for this run, and says so
On exit the project is removed with `down -v --remove-orphans`.

Environment (defaults): YUMDRAKE_COMPOSE_CHECK_PORT=18180,
YUMDRAKE_COMPOSE_CHECK_TLS_PORT=18543,
YUMDRAKE_COMPOSE_CHECK_REDIRECT_PORT=18081.

Exit codes:
  0  all checks passed
  1  a check failed
  2  usage error
  3  Docker is not available
USAGE
}

while getopts ":h" opt; do
	case "$opt" in
	h)
		usage
		exit 0
		;;
	*)
		usage >&2
		exit 2
		;;
	esac
done
if [ "$OPTIND" -le "$#" ]; then
	usage >&2
	exit 2
fi

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

if ! docker info >/dev/null 2>&1; then
	echo "compose-check: Docker is not available" >&2
	exit 3
fi
for tool in openssl curl python3; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		echo "compose-check: $tool is required" >&2
		exit 1
	fi
done

project="yumdrake-compose-check"
http_port="${YUMDRAKE_COMPOSE_CHECK_PORT:-18180}"
tls_port="${YUMDRAKE_COMPOSE_CHECK_TLS_PORT:-18543}"
redirect_port="${YUMDRAKE_COMPOSE_CHECK_REDIRECT_PORT:-18081}"
compose_dir="$repo_root/deploy/compose"

port_in_use() {
	if command -v lsof >/dev/null 2>&1; then
		lsof -nP -iTCP:"$1" -sTCP:LISTEN >/dev/null 2>&1
	else
		(exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null
	fi
}

for p in "$http_port" "$tls_port" "$redirect_port"; do
	if port_in_use "$p"; then
		echo "compose-check: FAIL: host port $p is already in use; set YUMDRAKE_COMPOSE_CHECK_PORT, YUMDRAKE_COMPOSE_CHECK_TLS_PORT or YUMDRAKE_COMPOSE_CHECK_REDIRECT_PORT" >&2
		exit 1
	fi
done

work_dir="$(mktemp -d)"
env_file="$work_dir/.env"
cookie_jar="$work_dir/cookies"
failures=0

compose() {
	docker compose -p "$project" --project-directory "$compose_dir" --env-file "$env_file" "$@"
}
# The production health checks probe every 5-10 s while a service starts, and each service waits for the one before
# it to be healthy, so every start spent ~20 s waiting for probes. This check-only override probes every second
# during the start period (Docker Engine 25+); the checks themselves and every other setting are the production ones.
fast_health="$work_dir/fast-health.yaml"
fast_health_tls="$work_dir/fast-health.tls.yaml"
cat >"$fast_health" <<'YAML'
services:
  postgres: { healthcheck: { start_interval: 1s } }
  valkey: { healthcheck: { start_interval: 1s } }
  orchestrator: { healthcheck: { start_interval: 1s } }
  runner: { healthcheck: { start_interval: 1s } }
  assistant: { healthcheck: { start_interval: 1s } }
YAML
cat >"$fast_health_tls" <<'YAML'
services:
  caddy: { healthcheck: { start_interval: 1s } }
YAML
compose_plain() { compose -f "$compose_dir/compose.yaml" -f "$fast_health" "$@"; }
# The subnet override exists only when TLS mode had to leave 172.29.77.0/24; it goes last so it wins.
tls_subnet_file="$work_dir/tls-subnet.yaml"
compose_tls() {
	local subnet_override=()
	if [ -f "$tls_subnet_file" ]; then subnet_override=(-f "$tls_subnet_file"); fi
	compose -f "$compose_dir/compose.yaml" -f "$compose_dir/compose.tls.yaml" -f "$fast_health" -f "$fast_health_tls" ${subnet_override[@]+"${subnet_override[@]}"} "$@"
}

# The images this check builds carry its own tags and are removed at the end.
built_images=(
	yumdrake-check/yumdrake-orchestrator:check
	yumdrake-check/yumdrake-runner:check
	yumdrake-check/yumdrake-assistant:check
	yumdrake-check/yumdrake-caddy:check
)

cleanup() {
	# Only this project, and only here.
	compose_tls down -v --remove-orphans >/dev/null 2>&1 || true
	compose_plain down -v --remove-orphans >/dev/null 2>&1 || true
	docker rmi "${built_images[@]}" >/dev/null 2>&1 || true
	rm -rf "$work_dir"
}
trap cleanup EXIT

pass() { echo "compose-check: PASS: $1"; }
fail() {
	echo "compose-check: FAIL: $1" >&2
	failures=$((failures + 1))
}
# check "description" command...   (runs the command, records PASS or FAIL)
check() {
	local what="$1"
	shift
	if "$@" >/dev/null 2>&1; then
		pass "$what"
	else
		fail "$what"
	fi
}
# abort stops the run at once: later checks would only repeat the same failure.
abort() {
	fail "$1"
	# The TLS file set is a superset, so this also shows the front when it ran.
	compose_tls ps >&2 || true
	compose_tls logs --tail 40 >&2 || true
	exit 1
}

# --- images -----------------------------------------------------------------
echo "compose-check: building the images"
# The images build at once: they share the web and module layers and the Go build cache mount.
build_pids=()
for svc in orchestrator runner assistant; do
	docker build -q -f "deploy/docker/$svc.Dockerfile" \
		--build-arg VERSION=check --build-arg COMMIT=check \
		-t "yumdrake-check/yumdrake-$svc:check" . >/dev/null &
	build_pids+=("$!")
done
build_index=0
for svc in orchestrator runner assistant; do
	wait "${build_pids[$build_index]}" || {
		fail "build of the $svc image"
		exit 1
	}
	build_index=$((build_index + 1))
done

# The services must refuse the unedited .env.example placeholders.
for svc in orchestrator runner; do
	for variable in YUMDRAKE_VALKEY_PASSWORD PGPASSWORD; do
		out="$(docker run --rm -e "$variable=<generated-password>" \
			"yumdrake-check/yumdrake-$svc:check" 2>&1)" && status=0 || status=$?
		if [ "$status" -ne 0 ] && [[ "$out" == *"$variable"*"placeholder"* ]]; then
			pass "the $svc refuses a placeholder $variable"
		else
			fail "the $svc did not refuse a placeholder $variable"
		fi
	done
done

# --- throwaway .env ---------------------------------------------------------
admin_email="admin@example.test"
admin_password="$(openssl rand -hex 16)"
umask 077
# Each service gets only its own keys. The public key is the one the runner
# prints for its own key (a public value), which the orchestrator seals deployment
# credentials to.
runner_secret_key="$(openssl rand -base64 32)"
deploy_public_key="$(docker run --rm -e "YUMDRAKE_LOCAL_RUNNER_SECRET_KEY=$runner_secret_key" \
	yumdrake-check/yumdrake-runner:check local-deploy-public-key)" || abort "the runner could not print its public key"
{
	echo "YUMDRAKE_IMAGE_REPO=yumdrake-check"
	echo "YUMDRAKE_VERSION=check"
	echo "YUMDRAKE_PUBLIC_HOST=localhost"
	echo "YUMDRAKE_CADDY_IMAGE=yumdrake-check/yumdrake-caddy:check"
	echo "YUMDRAKE_HTTP_BIND=127.0.0.1"
	echo "YUMDRAKE_HTTP_PORT=$http_port"
	echo "YUMDRAKE_HTTPS_PORT=$tls_port"
	echo "YUMDRAKE_HTTP_REDIRECT_PORT=$redirect_port"
	echo "YUMDRAKE_DATABASE_PASSWORD=$(openssl rand -hex 16)"
	echo "YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD=$(openssl rand -hex 16)"
	echo "YUMDRAKE_RUNNER_DATABASE_PASSWORD=$(openssl rand -hex 16)"
	echo "YUMDRAKE_ORCHESTRATOR_VALKEY_PASSWORD=$(openssl rand -hex 16)"
	echo "YUMDRAKE_RUNNER_VALKEY_PASSWORD=$(openssl rand -hex 16)"
	echo "YUMDRAKE_LOCAL_SECRET_KEY=$(openssl rand -base64 32)"
	echo "YUMDRAKE_LOCAL_SHARED_SECRET_KEY=$(openssl rand -base64 32)"
	echo "YUMDRAKE_LOCAL_RUNNER_SECRET_KEY=$runner_secret_key"
	echo "YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY=$deploy_public_key"
	echo "YUMDRAKE_RUNNER_REPLICAS=2"
	echo "YUMDRAKE_ASSISTANT_DATABASE_PASSWORD=$(openssl rand -hex 16)"
	echo "YUMDRAKE_ASSISTANT_SHARED_KEY=$(openssl rand -base64 32)"
	echo "YUMDRAKE_ASSISTANT_URL=http://assistant:8090"
	echo "COMPOSE_PROFILES=assistant"
} >"$env_file"

set_public_url() { echo "YUMDRAKE_PUBLIC_URL=$1" >>"$env_file"; }

# --- helpers ----------------------------------------------------------------
# sign_in <base-url> [curl args...]: 0 when the API sets a session cookie.
sign_in() {
	local base="$1"
	shift
	rm -f "$cookie_jar"
	local body
	body="$(printf '{"email":"%s","password":"%s"}' "$admin_email" "$admin_password")"
	local code
	code="$(curl -sS -o /dev/null -w '%{http_code}' -c "$cookie_jar" \
		-H "Origin: $base" -H 'Content-Type: application/json' \
		-d "$body" "$@" "$base/api/v1/auth/login")" || return 1
	[ "$code" = "200" ] && grep -q yumdrake_session "$cookie_jar"
}

assistant_available() {
	local out
	out="$(curl -fsS -b "$cookie_jar" "$1/api/v1/assistant/status")" || return 1
	[[ "$out" == *'"available":true'* || "$out" == *'"available": true'* ]]
}

readyz_ok() {
	local out
	out="$(curl -fsS "$@")" || return 1
	[[ "$out" == *'"status":"ok"'* || "$out" == *'"status": "ok"'* ]]
}

# root_serves_web <base-url> [curl args...]: / answers 200 with text/html, the web application's root element and
# X-Frame-Options: DENY (folded in from the former smoke check).
root_serves_web() {
	local headers body status
	headers="$(mktemp)"
	body="$(curl -s --max-time 10 -D "$headers" "$@" || true)"
	status="$(awk 'NR==1 {print $2}' "$headers" | tr -d '\r')"
	local ok=1
	[ "$status" = "200" ] || ok=0
	grep -qi '^content-type:.*text/html' "$headers" || ok=0
	grep -qi '^x-frame-options:[[:space:]]*DENY' "$headers" || ok=0
	grep -qF '<div id="root">' <<<"$body" || ok=0
	rm -f "$headers"
	[ "$ok" = 1 ]
}

# The production runner never registers the fake steps (smoke.sh checks that the dev setup does).
runner_has_no_fake_steps() {
	local logs
	logs="$(compose_plain logs runner 2>&1)" || return 1
	! grep -q 'fake steps are registered' <<<"$logs"
}

published_services() {
	# Services that publish at least one port, one per line.
	compose "$@" config --format json |
		python3 -c 'import json,sys
cfg=json.load(sys.stdin)
for name,svc in sorted(cfg["services"].items()):
    if svc.get("ports"):
        print(name)'
}

# --- plain mode -------------------------------------------------------------
plain_url="http://localhost:$http_port"
set_public_url "$plain_url"

echo "compose-check: plain mode: starting the stack"
compose_plain up -d --wait --wait-timeout 180 >/dev/null 2>&1 || abort "plain mode: the stack did not become healthy"
pass "plain mode: the stack is healthy"

if printf '%s\n' "$admin_password" |
	compose_plain exec -T orchestrator /yumdrake-orchestrator create-admin --email "$admin_email" --name "Compose Check" >/dev/null 2>&1; then
	pass "plain mode: admin created from stdin"
else
	abort "plain mode: create-admin failed"
fi

check "plain mode: the admin signs in through the API" sign_in "$plain_url"
check "plain mode: the assistant is available to the signed-in admin" assistant_available "$plain_url"
check "plain mode: /readyz reports ok" readyz_ok "$plain_url/readyz"
check "plain mode: / serves the web application with X-Frame-Options DENY" root_serves_web "$plain_url/"
check "plain mode: the runner registers no fake steps" runner_has_no_fake_steps

if [ "$(published_services -f "$compose_dir/compose.yaml")" = "orchestrator" ]; then
	pass "plain mode: only the orchestrator publishes a port"
else
	fail "plain mode: services publishing ports: $(published_services -f "$compose_dir/compose.yaml" | tr '\n' ' ')"
fi

echo "compose-check: plain mode: down and up again (volumes kept)"
compose_plain down >/dev/null 2>&1 || abort "plain mode: down failed"
compose_plain up -d --wait --wait-timeout 180 >/dev/null 2>&1 || abort "plain mode: the stack did not come back healthy"
pass "plain mode: the stack came back healthy"
check "plain mode: the same admin signs in after down and up" sign_in "$plain_url"

# --- TLS mode ---------------------------------------------------------------
echo "compose-check: TLS mode: starting the stack with the Caddy front"
# The TLS file gives the Compose network a fixed subnet, which replaces the
# network; stop the plain stack first (volumes kept) so nothing is attached.
compose_plain down >/dev/null 2>&1 || abort "TLS mode: stopping the plain stack failed"

# Networks in use on the host, one NAME CIDR line per subnet. This project's own network is not one of them.
taken_file="$work_dir/taken-networks.txt"
for network_id in $(docker network ls -q); do
	docker network inspect --format '{{range $c := .IPAM.Config}}{{$.Name}} {{$c.Subnet}}{{"\n"}}{{end}}' "$network_id" 2>/dev/null || true # removed since the listing
done | awk -v skip="${project}_default" '$1 != skip' >"$taken_file"

pick_status=0
tls_pick="$("$repo_root/scripts/pick-subnet.sh" --taken "$taken_file" \
	172.29.77.0/24 10.213.77.0/24 10.213.78.0/24 192.168.213.0/24)" || pick_status=$?
if [ "$pick_status" -eq 1 ]; then
	abort "TLS mode: no free subnet for the HTTPS front"
fi
if [ "$pick_status" -ne 0 ]; then
	abort "TLS mode: picking a subnet failed (exit $pick_status)"
fi
tls_subnet="$(printf '%s\n' "$tls_pick" | sed -n 's/^subnet=//p')"
tls_address="$(printf '%s\n' "$tls_pick" | sed -n 's/^address=//p')"
if [ "$tls_subnet" != "172.29.77.0/24" ]; then
	echo "compose-check: TLS mode uses $tls_subnet: 172.29.77.0/24 overlaps a Docker network on this host (see above)"
	cat >"$tls_subnet_file" <<YAML
networks:
  default:
    ipam:
      config: !override
        - subnet: $tls_subnet
services:
  orchestrator:
    environment:
      YUMDRAKE_TRUSTED_PROXIES: $tls_address
  caddy:
    networks:
      default:
        ipv4_address: $tls_address
YAML
fi

tls_url="https://localhost:$tls_port"
# The last assignment in an env file wins.
set_public_url "$tls_url"
compose_tls up -d --build --wait --wait-timeout 180 >/dev/null 2>&1 || abort "TLS mode: the stack did not become healthy"
pass "TLS mode: the stack is healthy"

# Verify against Caddy's own internal root, copied out of its data volume.
root_pem="$work_dir/caddy-root.pem"
for _ in $(seq 1 20); do
	if compose_tls cp caddy:/data/caddy/pki/authorities/local/root.crt "$root_pem" >/dev/null 2>&1; then
		break
	fi
	sleep 1
done
if [ -s "$root_pem" ]; then
	pass "TLS mode: Caddy's internal root certificate extracted"
	tls_args=(--cacert "$root_pem" --resolve "localhost:$tls_port:127.0.0.1")
else
	fail "TLS mode: could not extract Caddy's root certificate"
	tls_args=(-k)
fi

check "TLS mode: /readyz reports ok over HTTPS" readyz_ok "${tls_args[@]}" "$tls_url/readyz"
check "TLS mode: the sign-in page answers over HTTPS" \
	curl -fsS -o /dev/null -H 'Accept: text/html' "${tls_args[@]}" "$tls_url/"
check "TLS mode: the admin signs in over HTTPS" sign_in "$tls_url" "${tls_args[@]}"
hsts_sent() {
	curl -fsSI "$@" | grep -qi '^strict-transport-security:'
}
check "TLS mode: HSTS header is sent" hsts_sent "${tls_args[@]}" "$tls_url/"
# The redirect must point at the configured HTTPS port, not always 443.
redirects_to_configured_port() {
	local target
	target="$(curl -sS -o /dev/null -w '%{redirect_url}' "http://localhost:$redirect_port/some/path")" || return 1
	[ "$target" = "$tls_url/some/path" ]
}
check "TLS mode: the HTTP redirect goes to the configured HTTPS port" redirects_to_configured_port

tls_published="$(published_services -f "$compose_dir/compose.yaml" -f "$compose_dir/compose.tls.yaml")"
if [ "$tls_published" = "caddy" ]; then
	pass "TLS mode: only caddy publishes ports"
else
	fail "TLS mode: services publishing ports: $(echo "$tls_published" | tr '\n' ' ')"
fi

if [ "$failures" -ne 0 ]; then
	echo "compose-check: $failures check(s) failed" >&2
	exit 1
fi
echo "compose-check: all checks passed"
