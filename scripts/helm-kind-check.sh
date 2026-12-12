#!/usr/bin/env bash
# Helm kind check: installs the chart (deploy/helm/yumdrake) into a kind cluster for real.
set -euo pipefail

usage() {
	cat <<'USAGE'
Usage: scripts/helm-kind-check.sh [-h]

Runs against the current kubectl context, which must be a kind cluster (its name
starts with "kind-") that already holds the images yumdrake-orchestrator:dev,
yumdrake-runner:dev and yumdrake-assistant:dev (make images, then kind load
docker-image). CI creates the cluster; locally, create it yourself first.

What it does, in namespace yumdrake-kind:
  - applies deploy/helm/ci/backing-services.yaml (PostgreSQL and Valkey, the
    same images, users and ACL rules as deploy/compose)
  - generates the passwords and the four local keys with openssl rand, derives
    the runner's public key with the runner image, and creates the Secrets
    backing-services, yumdrake-migrate, yumdrake-orchestrator and
    yumdrake-runner; no value is ever printed
  - helm install --wait --timeout 10m with deploy/helm/ci/kind-values.yaml
    (the migrate hook Job runs first), then helm upgrade --wait once (the hook
    must run again cleanly)
  - port-forwards the orchestrator and checks /healthz and /readyz answer 200
    and /metrics answers 200 with a yumdrake_ line
  - checks every runner pod is Ready
On a failure it prints the pods, events, Jobs and pod logs. The namespace is
left in place (the CI cluster is thrown away); delete it with
kubectl delete namespace yumdrake-kind.

Needs on PATH: kubectl, helm, docker, openssl, curl.

Exit codes:
  0  all checks passed
  1  a check failed
  2  usage error
  3  a tool is missing or the kubectl context is not a kind cluster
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

namespace=yumdrake-kind
release=yumdrake
chart_dir=deploy/helm/yumdrake
ci_dir=deploy/helm/ci
env_label=kind
owner_label=platform-team

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

for tool in kubectl helm docker openssl curl; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		echo "helm-kind-check: $tool is not on PATH" >&2
		exit 3
	fi
done
context="$(kubectl config current-context 2>/dev/null || true)"
case "$context" in
kind-*) ;;
*)
	echo "helm-kind-check: the kubectl context is \"$context\", not a kind cluster (kind-*); refusing to install into it" >&2
	exit 3
	;;
esac

secret_dir="$(mktemp -d)"
chmod 700 "$secret_dir"
port_forward_pids=()

diagnostics() {
	echo "== helm-kind-check failed; diagnostics for namespace $namespace" >&2
	kubectl -n "$namespace" get pods,svc,jobs -o wide >&2 || true
	kubectl -n "$namespace" get events --sort-by=.lastTimestamp >&2 || true
	kubectl -n "$namespace" describe pods >&2 || true
	helm -n "$namespace" status "$release" >&2 || true
	local pod
	for pod in $(kubectl -n "$namespace" get pods -o name 2>/dev/null || true); do
		echo "== logs of $pod" >&2
		kubectl -n "$namespace" logs "$pod" --all-containers --tail=200 >&2 || true
		kubectl -n "$namespace" logs "$pod" --all-containers --previous --tail=100 >&2 2>/dev/null || true
	done
}

cleanup() {
	local status=$?
	trap - EXIT
	local pid
	for pid in "${port_forward_pids[@]:-}"; do
		[ -n "$pid" ] && kill "$pid" 2>/dev/null || true
	done
	rm -rf "$secret_dir"
	if [ "$status" -ne 0 ]; then
		diagnostics
	fi
	exit "$status"
}
trap cleanup EXIT

fail() {
	echo "helm-kind-check: $*" >&2
	exit 1
}

# write_secret_value <key> <value>: stores one Secret value as a file, never echoed.
write_secret_value() {
	printf '%s' "$2" >"$secret_dir/$1"
}

random_password() { openssl rand -hex 24; }
random_key() { openssl rand -base64 32; }

# create_secret <name> <key>...: a Secret from the files of those keys, labelled for ownership.
create_secret() {
	local name="$1"
	shift
	local args=() key
	for key in "$@"; do
		args+=("--from-file=$key=$secret_dir/$key")
	done
	kubectl -n "$namespace" create secret generic "$name" "${args[@]}" >/dev/null
	kubectl -n "$namespace" label secret "$name" app=yumdrake "env=$env_label" "owner=$owner_label" >/dev/null
}

echo "helm-kind-check: context $context, namespace $namespace"
kubectl create namespace "$namespace" >/dev/null
kubectl label namespace "$namespace" app=yumdrake "env=$env_label" "owner=$owner_label" >/dev/null

# Generated values. Passwords are hex, so they are safe in a Valkey ACL rule and a connection string.
owner_password="$(random_password)"
orchestrator_db_password="$(random_password)"
runner_db_password="$(random_password)"
orchestrator_valkey_password="$(random_password)"
runner_valkey_password="$(random_password)"
write_secret_value POSTGRES_PASSWORD "$owner_password"
write_secret_value ORCHESTRATOR_VALKEY_PASSWORD "$orchestrator_valkey_password"
write_secret_value RUNNER_VALKEY_PASSWORD "$runner_valkey_password"
write_secret_value YUMDRAKE_LOCAL_SECRET_KEY "$(random_key)"
write_secret_value YUMDRAKE_LOCAL_SHARED_SECRET_KEY "$(random_key)"
write_secret_value YUMDRAKE_LOCAL_RUNNER_SECRET_KEY "$(random_key)"
# The public key goes in through the environment, not the command line.
public_key="$(YUMDRAKE_LOCAL_RUNNER_SECRET_KEY="$(cat "$secret_dir/YUMDRAKE_LOCAL_RUNNER_SECRET_KEY")" \
	docker run --rm -e YUMDRAKE_LOCAL_RUNNER_SECRET_KEY yumdrake-runner:dev local-deploy-public-key)" ||
	fail "could not derive the runner public key with yumdrake-runner:dev"
[ -n "$public_key" ] || fail "the runner image printed no public key"
write_secret_value YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY "$public_key"

# Each Secret holds only its component's keys (the orchestrator gets no runner key).
create_secret backing-services POSTGRES_PASSWORD ORCHESTRATOR_VALKEY_PASSWORD RUNNER_VALKEY_PASSWORD

write_secret_value PGPASSWORD "$owner_password"
write_secret_value YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD "$orchestrator_db_password"
write_secret_value YUMDRAKE_RUNNER_DATABASE_PASSWORD "$runner_db_password"
create_secret yumdrake-migrate PGPASSWORD YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD YUMDRAKE_RUNNER_DATABASE_PASSWORD \
	YUMDRAKE_LOCAL_SECRET_KEY YUMDRAKE_LOCAL_SHARED_SECRET_KEY YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY

write_secret_value PGPASSWORD "$orchestrator_db_password"
write_secret_value YUMDRAKE_VALKEY_PASSWORD "$orchestrator_valkey_password"
create_secret yumdrake-orchestrator PGPASSWORD YUMDRAKE_VALKEY_PASSWORD \
	YUMDRAKE_LOCAL_SECRET_KEY YUMDRAKE_LOCAL_SHARED_SECRET_KEY YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY

write_secret_value PGPASSWORD "$runner_db_password"
write_secret_value YUMDRAKE_VALKEY_PASSWORD "$runner_valkey_password"
create_secret yumdrake-runner PGPASSWORD YUMDRAKE_VALKEY_PASSWORD \
	YUMDRAKE_LOCAL_SHARED_SECRET_KEY YUMDRAKE_LOCAL_RUNNER_SECRET_KEY

echo "helm-kind-check: starting PostgreSQL and Valkey"
kubectl apply -f "$ci_dir/backing-services.yaml" >/dev/null
kubectl -n "$namespace" rollout status deployment/postgres --timeout=300s
kubectl -n "$namespace" rollout status deployment/valkey --timeout=300s

echo "helm-kind-check: helm install (the migrate hook Job runs first)"
helm install "$release" "$chart_dir" -n "$namespace" -f "$ci_dir/kind-values.yaml" --wait --timeout 10m
echo "helm-kind-check: helm upgrade (the migrate hook Job runs again)"
helm upgrade "$release" "$chart_dir" -n "$namespace" -f "$ci_dir/kind-values.yaml" --wait --timeout 10m

# The main Service and the metrics Service both carry the orchestrator labels; the metrics one ends in -metrics.
orchestrator_services="$(kubectl -n "$namespace" get svc -l app.kubernetes.io/component=orchestrator -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')"
orchestrator_service="$(printf '%s\n' "$orchestrator_services" | grep -v -e '-metrics$' | head -n 1)"
metrics_service="$(printf '%s\n' "$orchestrator_services" | grep -e '-metrics$' | head -n 1)"
[ -n "$orchestrator_service" ] || fail "no orchestrator Service found"
[ -n "$metrics_service" ] || fail "no orchestrator metrics Service found"

http_port=18080
metrics_port=19464
kubectl -n "$namespace" port-forward "svc/$orchestrator_service" "$http_port:80" >/dev/null &
port_forward_pids+=("$!")
kubectl -n "$namespace" port-forward "svc/$metrics_service" "$metrics_port:9464" >/dev/null &
port_forward_pids+=("$!")

# fetch <url>: prints the body when the status is 200, retrying while the forward starts.
fetch() {
	local url="$1" body
	for _ in $(seq 1 30); do
		if body="$(curl -fsS --max-time 5 "$url" 2>/dev/null)"; then
			printf '%s' "$body"
			return 0
		fi
		sleep 2
	done
	return 1
}

echo "helm-kind-check: checking /healthz, /readyz and /metrics"
fetch "http://localhost:$http_port/healthz" >/dev/null || fail "/healthz did not answer 200"
fetch "http://localhost:$http_port/readyz" >/dev/null || fail "/readyz did not answer 200"
metrics="$(fetch "http://localhost:$metrics_port/metrics")" || fail "/metrics did not answer 200"
grep -q '^yumdrake_' <<<"$metrics" || fail "/metrics has no yumdrake_ line"

echo "helm-kind-check: checking the runner pods"
runner_pods="$(kubectl -n "$namespace" get pods -l app.kubernetes.io/component=runner -o name)"
[ -n "$runner_pods" ] || fail "no runner pods found"
kubectl -n "$namespace" wait --for=condition=Ready pod -l app.kubernetes.io/component=runner --timeout=120s

echo "helm-kind-check: ok"
