#!/usr/bin/env bash
# 0.4a — поднять локальный dev-стенд (kind + Garage S3 + 1×Postgres(storcon) + secrets) на homelab.
# CP-БД появится отдельно к задаче 0.6 (стаб-cplane). Идемпотентно; kubectl пиннятся на контекст стенда.
# Отличия от архивного P0.1: kind с registry-mirror на localhost:5000 (own-build образы, 0.3a),
# neon-registry в сети kind + именованный том + ассерты pull'а (находки ревью 0.3a/0.4a).
# ИНВАРИАНТ СОСТОЯНИЯ: garage/storage-db на emptyDir — их рестарт обнуляет S3/storcon-БД, тогда как
# PVC будущих STS переживают; при расщеплении состояния полный reset: down.sh && up.sh.
set -euo pipefail

CLUSTER="${CLUSTER:-neon-stand}"
REGISTRY_NAME="${REGISTRY_NAME:-neon-registry}"
REGISTRY_PORT="${REGISTRY_PORT:-5000}"
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
KCTX="kind-$CLUSTER"

# kind/kubectl живут в ~/.local/bin (не в дефолтном PATH под SSH)
export PATH="$HOME/.local/bin:$PATH"
k() { kubectl --context "$KCTX" "$@"; }

# --- preconditions ---
for bin in docker kind kubectl; do
  command -v "$bin" >/dev/null 2>&1 || { echo "ERROR: '$bin' not found in PATH" >&2; exit 1; }
done
docker info >/dev/null 2>&1 || { echo "ERROR: docker daemon not reachable" >&2; exit 1; }

# --- guard: bucket-creds MUST match между garage.yaml (GARAGE_DEFAULT_*) и secrets.yaml (AWS_*) ---
g_ak=$(grep -oE 'GK[0-9a-f]{24}' "$DIR/garage.yaml" | head -1)
s_ak=$(grep -oE 'GK[0-9a-f]{24}' "$DIR/secrets.yaml" | head -1)
g_sk=$(grep -A1 GARAGE_DEFAULT_SECRET_KEY "$DIR/garage.yaml" | grep -oE '[0-9a-f]{64}' | head -1)
s_sk=$(grep AWS_SECRET_ACCESS_KEY "$DIR/secrets.yaml" | grep -oE '[0-9a-f]{64}' | head -1)
{ [ -n "$g_ak" ] && [ "$g_ak" = "$s_ak" ]; } || { echo "ERROR: access key differs garage.yaml vs secrets.yaml" >&2; exit 1; }
{ [ -n "$g_sk" ] && [ "$g_sk" = "$s_sk" ]; } || { echo "ERROR: secret key differs garage.yaml vs secrets.yaml" >&2; exit 1; }

# --- local registry (own-build образы 0.3a): создать если отсутствует ---
if [ "$(docker inspect -f '{{.State.Running}}' "$REGISTRY_NAME" 2>/dev/null || true)" != "true" ]; then
  echo "Starting registry '$REGISTRY_NAME' on :$REGISTRY_PORT (named volume neon-registry-data)..."
  docker run -d --restart=always -p "${REGISTRY_PORT}:5000" \
    -v neon-registry-data:/var/lib/registry --name "$REGISTRY_NAME" registry:2
fi

# --- ассерт: own-build образы пина присутствуют в registry (пустой registry = молчаливо мёртвый стенд) ---
PIN_TAG="${PIN_TAG:-8f60b04}"
curl -fsS "http://localhost:${REGISTRY_PORT}/v2/neon-storage/tags/list" | grep -q "$PIN_TAG" \
  || { echo "ERROR: neon-storage:$PIN_TAG отсутствует в registry — прогоните hack/neon-build/build.sh" >&2; exit 1; }

# --- kind cluster с registry-mirror (создать только если отсутствует) ---
if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  echo "kind cluster '$CLUSTER' already exists, skipping creation."
else
  echo "Creating kind cluster '$CLUSTER' with registry mirror -> $REGISTRY_NAME:5000..."
  cat <<EOF | kind create cluster --name "$CLUSTER" --config=-
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
containerdConfigPatches:
- |-
  [plugins."io.containerd.grpc.v1.cri".registry]
    config_path = "/etc/containerd/certs.d"
EOF
fi

# --- mirror hosts.toml на узлах: ИДЕМПОТЕНТНО при каждом запуске (не только при создании кластера) ---
# (находка ревью 0.4a: прерванный create или кластер старого скрипта оставались без зеркала молча)
for node in $(kind get nodes --name "$CLUSTER"); do
  docker exec "$node" mkdir -p "/etc/containerd/certs.d/localhost:${REGISTRY_PORT}"
  cat <<EOF | docker exec -i "$node" cp /dev/stdin "/etc/containerd/certs.d/localhost:${REGISTRY_PORT}/hosts.toml"
[host."http://${REGISTRY_NAME}:5000"]
  capabilities = ["pull", "resolve"]
EOF
done

# --- подключить registry к сети kind (идемпотентно) ---
if [ "$(docker inspect -f '{{json .NetworkSettings.Networks.kind}}' "$REGISTRY_NAME" 2>/dev/null || echo null)" = "null" ]; then
  echo "Connecting '$REGISTRY_NAME' to docker network 'kind'..."
  docker network connect kind "$REGISTRY_NAME"
fi

# --- apply stand manifests (idempotent; kustomization.yaml is the single manifest list,
# --- shared with the e2e suite's createInfra) ---
k apply -k "$DIR"

# --- wait for rollout ---
k -n neon rollout status deploy/garage-e2e --timeout=180s
k -n neon rollout status deploy/storage-db-e2e --timeout=180s

# --- positive readiness assertions ---
# --- ассерт F2: узел реально тянет own-build образ через зеркало (не из кэша подов) ---
echo "Asserting node can pull own-build image via mirror..."
node="$(kind get nodes --name "$CLUSTER" | head -1)"
docker exec "$node" crictl pull "localhost:${REGISTRY_PORT}/neon-storage:${PIN_TAG}" >/dev/null \
  || { echo "ERROR: узел не тянет localhost:${REGISTRY_PORT}/neon-storage:${PIN_TAG} через зеркало" >&2; exit 1; }
echo "  pull OK"

echo "Asserting Garage bucket 'neon-e2e-bucket' exists..."
for i in $(seq 1 30); do
  k -n neon exec deploy/garage-e2e -- /garage bucket info neon-e2e-bucket >/dev/null 2>&1 && { echo "  bucket OK"; break; }
  [ "$i" -eq 30 ] && { echo "ERROR: bucket 'neon-e2e-bucket' not present within 60s" >&2; exit 1; }
  sleep 2
done

echo "Asserting Postgres answers SELECT 1 over TCP (storcon uri)..."
uri="$(k -n neon get secret cluster-e2e-storcon-db -o jsonpath='{.data.uri}' | base64 -d)"
for i in $(seq 1 30); do
  [ "$(k -n neon exec deploy/storage-db-e2e -- psql "$uri" -tAc 'SELECT 1' 2>/dev/null | tr -d '[:space:]')" = "1" ] && { echo "  SELECT 1 OK"; break; }
  [ "$i" -eq 30 ] && { echo "ERROR: storcon DB did not answer SELECT 1 within 60s" >&2; exit 1; }
  sleep 2
done

echo
echo "Stand is up (context $KCTX, namespace neon):"
k -n neon get deploy,svc,secret
