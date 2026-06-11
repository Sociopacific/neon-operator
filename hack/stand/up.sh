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

# L1-замок СТЕНДА в самом инструменте (0.3c: ночной гейт не должен интерлививаться с ручным up/down)
exec {standlock}>/var/lock/neon-stand.lock
flock -w 600 "$standlock" || { echo "ERROR: /var/lock/neon-stand.lock занят (гейт/другой up-down?)"; exit 1; }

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

# --- local registry (own-build образы 0.3a): биндинг ТОЛЬКО 127.0.0.1 (0.3c: 0.0.0.0 отдавал
# --- запись в registry всей LAN — supply-chain дыра own-build; kind-зеркало ходит по docker-сети
# --- neon-registry:5000 и от биндинга не зависит). Несоответствие биндинга ⇒ пересоздание
# --- (named volume переживает).
current_bind="$(docker inspect -f '{{range $p, $b := .NetworkSettings.Ports}}{{range $b}}{{.HostIp}}{{end}}{{end}}' "$REGISTRY_NAME" 2>/dev/null || true)"
if [ "$(docker inspect -f '{{.State.Running}}' "$REGISTRY_NAME" 2>/dev/null || true)" = "true" ] && [ "$current_bind" != "127.0.0.1" ]; then
  echo "Registry '$REGISTRY_NAME' слушает '$current_bind' вместо 127.0.0.1 — пересоздаю (том сохраняется)..."
  docker rm -f "$REGISTRY_NAME" >/dev/null
fi
# Сеть: ТОЛЬКО kind (не default bridge): на bridge живут посторонние контейнеры этого хоста
# (vllm-bench и будущие) с анонимной записью в registry — канонические артефакты пина должны быть
# недоступны для записи co-tenant'ам (ревью 0.3c F6). Остаточные писатели: хост (127.0.0.1) и
# поды/узлы stand-кластера через kind-сеть — это наш собственный периметр, фиксируется честно.
docker network inspect kind >/dev/null 2>&1 || docker network create kind >/dev/null
if [ "$(docker inspect -f '{{.State.Running}}' "$REGISTRY_NAME" 2>/dev/null || true)" = "true" ] \
   && docker inspect -f '{{json .NetworkSettings.Networks}}' "$REGISTRY_NAME" | grep -q '"bridge"'; then
  echo "Registry '$REGISTRY_NAME' висит на default bridge — пересоздаю в сети kind (том сохраняется)..."
  docker rm -f "$REGISTRY_NAME" >/dev/null
fi
if [ "$(docker inspect -f '{{.State.Running}}' "$REGISTRY_NAME" 2>/dev/null || true)" != "true" ]; then
  echo "Starting registry '$REGISTRY_NAME' on 127.0.0.1:$REGISTRY_PORT (named volume neon-registry-data, network kind)..."
  docker rm -f "$REGISTRY_NAME" >/dev/null 2>&1 || true
  docker run -d --restart=always --network kind -p "127.0.0.1:${REGISTRY_PORT}:5000" \
    -v neon-registry-data:/var/lib/registry --name "$REGISTRY_NAME" registry:2
fi
# readiness: свежесозданный контейнер не мгновенно слушает — ассерт тегов без ожидания ловит
# connection refused и валит up.sh ДО подключения registry к kind-сети (найдено тестом 0.3c)
for i in $(seq 1 30); do
  curl -fsS "http://localhost:${REGISTRY_PORT}/v2/" >/dev/null 2>&1 && break
  [ "$i" -eq 30 ] && { echo "ERROR: registry не отвечает на /v2/ за 30с" >&2; exit 1; }
  sleep 1
done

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
