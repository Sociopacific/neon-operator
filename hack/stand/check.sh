#!/usr/bin/env bash
# 0.3c — быстрая проверка здоровья стенда (фактор из ассертов up.sh): различает «стенд нездоров,
# нужен reset» от «регрессия e2e» (reboot-модель гейта). Exit 0 = здоров.
set -euo pipefail
export PATH="$HOME/.local/bin:$PATH"
CLUSTER="${CLUSTER:-neon-stand}"
KCTX="kind-$CLUSTER"
k() { kubectl --context "$KCTX" "$@"; }

docker info >/dev/null 2>&1 || { echo "docker недоступен"; exit 1; }
kind get clusters 2>/dev/null | grep -qx "$CLUSTER" || { echo "кластер $CLUSTER отсутствует"; exit 1; }
k get nodes --no-headers 2>/dev/null | grep -q ' Ready' || { echo "узел не Ready"; exit 1; }
k -n neon exec deploy/garage-e2e -- /garage bucket info neon-e2e-bucket >/dev/null 2>&1 \
  || { echo "garage/bucket нездоров (emptyDir после ребута? нужен down.sh && up.sh)"; exit 1; }
uri="$(k -n neon get secret cluster-e2e-storcon-db -o jsonpath='{.data.uri}' 2>/dev/null | base64 -d)" || { echo "секрет storcon-db отсутствует"; exit 1; }
[ "$(k -n neon exec deploy/storage-db-e2e -- psql "$uri" -tAc 'SELECT 1' 2>/dev/null | tr -d '[:space:]')" = "1" ] \
  || { echo "storcon-db не отвечает SELECT 1"; exit 1; }
echo "stand healthy"
