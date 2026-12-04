#!/usr/bin/env bash
# Starts (or updates) a copy of the demo with the feature-test overlay, under a Compose project of its own.
set -euo pipefail

usage() {
	cat <<'USAGE'
Usage: scripts/demo-new-features-up.sh [up | down | -h]

  up    (default) build and start the demo with deploy/compose/compose.features.yaml: the demo's services, its local
        AWS (Floci), and a helper that stands in for Slack, a webhook receiver and a flaky address. Makes a
        throwaway certificate authority under deploy/compose/features-certs first.
  down  remove the floci-aws-* containers of this project's network, then the project with its volumes.

It never touches the project of `make demo` (yumdrake-demo), the development stack or any other project: the Compose
project, the host ports, the images, the Floci registry container and its port range all have names of their own.

Environment (default):
  YUMDRAKE_FT_PROJECT=yumdrake-demotest   YUMDRAKE_FT_PORT=18480 (the web application and API)
  YUMDRAKE_FT_FLOCI_PORT=18766            YUMDRAKE_FT_HELPER_PORT=18481
  YUMDRAKE_FT_REGISTRY_PORTS=5500-5599
  YUMDRAKE_FT_PLAIN=1  start the ordinary demo without the overlay (use another project name and ports)

Exit codes: 0 done, 1 failure, 2 usage error, 3 Docker is not available.
USAGE
}

action="up"
case "${1:-up}" in
-h | --help) usage; exit 0 ;;
up | down) action="${1:-up}" ;;
*) usage >&2; exit 2 ;;
esac
[ $# -le 1 ] || { usage >&2; exit 2; }

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"
docker info >/dev/null 2>&1 || { echo "demo-new-features-up: Docker is not available" >&2; exit 3; }

project="${YUMDRAKE_FT_PROJECT:-yumdrake-demotest}"
case "$project" in
yumdrake-demo | yumdrake | yumdrake-compose | yumdrake-demo-check)
	echo "demo-new-features-up: refusing project name $project: it belongs to something else" >&2
	exit 2
	;;
esac
port="${YUMDRAKE_FT_PORT:-18480}"
floci_port="${YUMDRAKE_FT_FLOCI_PORT:-18766}"
helper_port="${YUMDRAKE_FT_HELPER_PORT:-18481}"
registry_ports="${YUMDRAKE_FT_REGISTRY_PORTS:-5500-5599}"
registry_name="floci-aws-${project}-ecr-registry"
compose_dir="$repo_root/deploy/compose"
certs_dir="$compose_dir/features-certs"
state_dir="$repo_root/.demo-features"
env_file="$state_dir/$project.env"
network="${project}_default"

mkdir -p "$state_dir"
grep -vE '^(YUMDRAKE_HTTP_PORT|YUMDRAKE_PUBLIC_URL|YUMDRAKE_IMAGE_REPO|YUMDRAKE_VERSION|YUMDRAKE_DEMO_FLOCI_PORT)=' \
	"$compose_dir/demo/demo.env" >"$env_file"
{
	echo "YUMDRAKE_IMAGE_REPO=$project"
	echo "YUMDRAKE_VERSION=local"
	echo "YUMDRAKE_HTTP_PORT=$port"
	echo "YUMDRAKE_PUBLIC_URL=http://localhost:$port"
	echo "YUMDRAKE_DEMO_FLOCI_PORT=$floci_port"
	echo "YUMDRAKE_DEMO_HELPER_PORT=$helper_port"
	echo "YUMDRAKE_DEMO_REGISTRY_NAME=$registry_name"
	echo "YUMDRAKE_DEMO_REGISTRY_PORT_FROM=${registry_ports%-*}"
	echo "YUMDRAKE_DEMO_REGISTRY_PORT_TO=${registry_ports#*-}"
	echo "YUMDRAKE_DEMO_CERTS_DIR=$certs_dir"
} >>"$env_file"

# YUMDRAKE_FT_PLAIN=1 starts the ordinary demo (no overlay): to show that the feature material is not part of it.
overlay=(-f "$compose_dir/compose.features.yaml")
[ -z "${YUMDRAKE_FT_PLAIN:-}" ] || overlay=()

compose() {
	docker compose -p "$project" --project-directory "$compose_dir" --env-file "$env_file" \
		-f "$compose_dir/compose.yaml" -f "$compose_dir/compose.demo.yaml" ${overlay[@]+"${overlay[@]}"} "$@"
}

if [ "$action" = "down" ]; then
	# Floci's registries all use one Docker volume (floci-aws-ecr-registry-data): an image that is already there under
	# the same repository and tag is not pushed again, so a rebuilt demo binary would never reach it. Only the
	# repositories this feature copy creates and no other demo has (see cmd/yumdrake-demo/features.go) are emptied.
	for repository in yd-batch-demo-dev yd-promote-src-demo; do
		docker exec "$registry_name" sh -c "rm -rf /var/lib/registry/docker/registry/v2/repositories/*/*/$repository" >/dev/null 2>&1 || true
	done
	"$repo_root/scripts/floci-clean.sh" --network "$network"
	docker rm -f "$registry_name" >/dev/null 2>&1 || true
	compose down -v --remove-orphans
	# Floci runs a task from the image the Docker daemon already holds under the same name. The copies of these two
	# repositories are removed, unless another Compose project publishes this Floci port (then the names are not ours).
	other="$(docker ps --filter "publish=$floci_port" --format '{{.Label "com.docker.compose.project"}}' | grep -vx "$project" || true)"
	if [ -n "$other" ]; then
		echo "demo-new-features-up: port $floci_port is also published by project(s) $other: the Docker images are left alone" >&2
	else
		for image in $(docker images --format '{{.Repository}}:{{.Tag}}' | grep -E "\.localhost:${floci_port}/(yd-batch-demo-dev|yd-promote-src-demo)" || true); do
			docker rmi "$image" >/dev/null 2>&1 || true
		done
	fi
	exit 0
fi

for p in "$port" "$floci_port" "$helper_port"; do
	if lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1 && [ -z "$(docker ps -q --filter "label=com.docker.compose.project=$project" --filter "publish=$p")" ]; then
		echo "demo-new-features-up: host port $p is in use by something else; set YUMDRAKE_FT_PORT, _FLOCI_PORT or _HELPER_PORT" >&2
		exit 1
	fi
done

# A throwaway CA and a server certificate for the webhook receiver (the host name "receiver" in the Compose network).
if [ ! -s "$certs_dir/ca.pem" ] || [ ! -s "$certs_dir/receiver.pem" ]; then
	mkdir -p "$certs_dir"
	umask 077
	openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=yumdrake demo feature-test CA" \
		-keyout "$certs_dir/ca.key" -out "$certs_dir/ca.pem" >/dev/null 2>&1
	openssl req -newkey rsa:2048 -nodes -subj "/CN=receiver" -keyout "$certs_dir/receiver.key" -out "$certs_dir/receiver.csr" >/dev/null 2>&1
	printf 'subjectAltName=DNS:receiver,DNS:helper\nbasicConstraints=CA:FALSE\nextendedKeyUsage=serverAuth\n' >"$certs_dir/ext.cnf"
	openssl x509 -req -in "$certs_dir/receiver.csr" -CA "$certs_dir/ca.pem" -CAkey "$certs_dir/ca.key" -CAcreateserial \
		-days 30 -extfile "$certs_dir/ext.cnf" -out "$certs_dir/receiver.pem" >/dev/null 2>&1
	chmod 644 "$certs_dir"/*.pem "$certs_dir"/receiver.key
fi

echo "demo-new-features-up: project $project, web http://localhost:$port, Floci http://localhost:$floci_port, helper http://localhost:$helper_port"
compose up -d --build --wait --wait-timeout 900
# `up --wait` can return while the demo helper is between two seeding attempts: wait for its own health.
for _ in $(seq 1 360); do
	[ "$(docker inspect -f '{{.State.Health.Status}}' "$(compose ps -q demo)" 2>/dev/null || true)" = "healthy" ] && break
	sleep 5
done
echo "demo-new-features-up: ready. Sign-ins: admin@demo.yumdrake.test / demo-admin-password (deployer, viewer: see make demo)"
echo "demo-new-features-up: next: scripts/demo-new-features.sh http://localhost:$port"
