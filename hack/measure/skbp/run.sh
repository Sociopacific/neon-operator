#!/usr/bin/env bash
# 1.2/D.5 — замер backpressure-GUC и SK write-stop (план docs/plans/1.2.md).
# Подкоманды: up | guc-on | guc-off | sk-limit <bytes>|off | load <sec> | watch <sec> |
#             s3-stop | s3-cont | a2 | a | b | status | down
# Предпосылка: оператор с изменениями 1.2 задеплоен (make test-e2e-stand), CRDs установлены.
# Сценарии держат exclusive L1-flock. Отказ S3 = SIGSTOP процессу garage (TCP-зависание — честная
# модель аварии; данные emptyDir НЕ теряются; CONT возвращает). Trap гарантирует CONT.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
export PATH="$HOME/.local/bin:$PATH"

NS=neon
CL=skbp                       # имя измерительного кластера
OUT="${OUT:-out}"
# образы — те же, что у гейта (3-сторонняя сверка пина держит их актуальными)
NEON_IMAGE="${E2E_NEON_IMAGE:-localhost:5000/neon-storage:8f60b04@sha256:dc8b9d1df446b08b4f2cde1fe6a8e888134def9e65ec1c128b8a68fc03ee0ea3}"
COMPUTE_IMAGE_TMPL="${E2E_COMPUTE_IMAGE:-localhost:5000/neon-compute-node-v%d:8f60b04}"
APPLY_LAG_MB="${APPLY_LAG_MB:-64}"
SK_LIMIT_BYTES="${SK_LIMIT_BYTES:-268435456}" # 256MiB

k() { kubectl -n $NS "$@"; }

with_l1() {
  exec {l1}>/var/lock/neon-stand.lock
  flock -w 120 "$l1" || { echo "ERROR: стенд-лок занят" >&2; exit 1; }
}

compute_pod() { k get pods -l app=compute-node -o name 2>/dev/null | grep "$CL" | head -1 | cut -d/ -f2; }
# fallback: лейблы compute могут отличаться — ищем по имени деплоймента ветки
compute_pod2() { k get pods -o name | grep -E "skbp-branch" | head -1 | cut -d/ -f2; }
garage_pod() { k get pods -o name | grep garage | head -1 | cut -d/ -f2; }
sk_pod() { echo "$CL-safekeeper-${1:-1}-0"; }

psqlc() { # psql в compute; timeout — kubectl exec к умершему поду висит вечно
  local pod; pod="$(compute_pod || true)"; [ -n "$pod" ] || pod="$(compute_pod2)"
  timeout 30 kubectl -n $NS exec "$pod" -- psql -p 55433 -U cloud_admin -d postgres -tAc "$1"
}

case "${1:-}" in
up) # измерительный кластер: секреты, отдельная placement-БД storcon, Cluster, PS, 3 SK, Project, Branch
  k get secret cluster-e2e-bucket-creds -o json | \
    python3 -c "import json,sys; s=json.load(sys.stdin); s['metadata']={'name':'$CL-bucket-creds','namespace':'$NS'}; print(json.dumps(s))" | k apply -f - >/dev/null
  # storcon ДВУХ кластеров не должны делить placement-БД — отдельная база в том же постгресе
  k exec deploy/storage-db-e2e -- psql -U postgres -tAc \
    "SELECT 1 FROM pg_database WHERE datname='${CL}_storcon'" | grep -q 1 || \
    k exec deploy/storage-db-e2e -- psql -U postgres -c "CREATE DATABASE ${CL}_storcon"
  kubectl -n $NS create secret generic $CL-storcon-db \
    --from-literal=uri="postgresql://postgres:postgres@storage-db-e2e:5432/${CL}_storcon?sslmode=disable" \
    --dry-run=client -o yaml | k apply -f - >/dev/null
  cat <<EOF | kubectl apply -f -
apiVersion: neon.oltp.molnett.org/v1alpha1
kind: Cluster
metadata: {name: $CL, namespace: $NS}
spec:
  numSafekeepers: 3
  defaultPGVersion: 17
  neonImage: "$NEON_IMAGE"
  computeImage: "$COMPUTE_IMAGE_TMPL"
  bucketCredentialsSecret: {name: $CL-bucket-creds, namespace: $NS}
  storageControllerDatabaseSecret: {name: $CL-storcon-db, key: uri}
---
apiVersion: neon.oltp.molnett.org/v1alpha1
kind: Pageserver
metadata: {name: $CL-ps, namespace: $NS}
spec:
  id: 21
  cluster: $CL
  bucketCredentialsSecret: {name: $CL-bucket-creds, namespace: $NS}
  storageConfig: {size: 10Gi}
EOF
  for id in 1 2 3; do
    cat <<EOF | kubectl apply -f -
apiVersion: neon.oltp.molnett.org/v1alpha1
kind: Safekeeper
metadata: {name: $CL-sk-$id, namespace: $NS}
spec:
  id: $id
  cluster: $CL
  bucketCredentialsSecret: {name: $CL-bucket-creds, namespace: $NS}
  storageConfig: {size: 5Gi}
EOF
  done
  echo "ждём storcon/PS/SK..."
  k rollout status deploy/$CL-storage-controller --timeout=300s 2>/dev/null || true
  for s in $CL-safekeeper-1 $CL-safekeeper-2 $CL-safekeeper-3 $CL-pageserver-21; do
    k rollout status sts/$s --timeout=300s 2>/dev/null || echo "  (sts $s ещё не готов — проверь status)"
  done
  cat <<EOF | kubectl apply -f -
apiVersion: neon.oltp.molnett.org/v1alpha1
kind: Project
metadata: {name: $CL-project, namespace: $NS}
spec: {cluster: $CL}
---
apiVersion: neon.oltp.molnett.org/v1alpha1
kind: Branch
metadata: {name: $CL-branch, namespace: $NS}
spec: {projectID: $CL-project, pgVersion: 17}
EOF
  echo "ждём compute..."
  for i in $(seq 1 60); do
    p="$(compute_pod2 || true)"; [ -n "$p" ] && k get pod "$p" -o jsonpath='{.status.phase}' | grep -q Running && break
    sleep 5
  done
  psqlc "SELECT 1" && echo "OK: кластер $CL жив (SELECT 1)"
  ;;
guc-on)
  # КРИТИЧНО (находка 1.2): hadron-обёртка глушит весь backpressure при neon.max_cluster_size<0
  # (дефолт -1) — lag-GUC без него МЕРТВЫ (walproposer_pg.c:440-443). Облако всегда задаёт quota.
  kubectl -n $NS set env deploy/neon-controller-manager \
    CP_EXTRA_PG_SETTINGS="max_replication_apply_lag=${APPLY_LAG_MB}:integer;neon.max_cluster_size=10240:integer" >/dev/null
  kubectl -n $NS rollout status deploy/neon-controller-manager --timeout=120s >/dev/null
  # PGC_POSTMASTER: применяется только при старте compute — пересоздаём под
  k delete pod "$(compute_pod2)" --wait=false 2>/dev/null || true
  for i in $(seq 1 60); do
    psqlc "SHOW max_replication_apply_lag" 2>/dev/null | grep -q "${APPLY_LAG_MB}MB" && { echo "OK: GUC активен (${APPLY_LAG_MB}MB)"; exit 0; }
    sleep 5
  done
  echo "ERROR: GUC не применился за 300 с" >&2; exit 1
  ;;
guc-off)
  kubectl -n $NS set env deploy/neon-controller-manager CP_EXTRA_PG_SETTINGS- >/dev/null
  kubectl -n $NS rollout status deploy/neon-controller-manager --timeout=120s >/dev/null
  k delete pod "$(compute_pod2)" --wait=false 2>/dev/null || true
  for i in $(seq 1 60); do
    psqlc "SHOW max_replication_apply_lag" 2>/dev/null | grep -q '^-1$' && { echo "OK: GUC снят"; exit 0; }
    sleep 5
  done
  echo "ERROR: GUC не снялся за 300 с" >&2; exit 1
  ;;
sk-limit) # <bytes> | off — патч всех SK CR
  VAL="${2:?bytes|off}"
  for id in 1 2 3; do
    if [ "$VAL" = "off" ]; then
      kubectl -n $NS patch safekeeper $CL-sk-$id --type=json \
        -p '[{"op":"remove","path":"/spec/maxTimelineDiskUsageBytes"}]' 2>/dev/null || true
    else
      kubectl -n $NS patch safekeeper $CL-sk-$id --type=merge \
        -p "{\"spec\":{\"maxTimelineDiskUsageBytes\":$VAL}}"
    fi
  done
  for id in 1 2 3; do k rollout status sts/$CL-safekeeper-$id --timeout=180s; done
  echo "OK: sk-limit=$VAL"
  ;;
load) # <sec>: фоновые INSERT-пачки ~8MB, лог темпа коммитов в CSV
  SECS="${2:?seconds}"; mkdir -p "$OUT"
  psqlc "CREATE TABLE IF NOT EXISTS blob(x bytea)" >/dev/null
  echo "ts,batch,commit_ms,status" >> "$OUT/load.csv"
  end=$(( $(date +%s) + SECS )); n=0
  while [ "$(date +%s)" -lt "$end" ]; do
    n=$((n+1)); t0=$(date +%s%3N)
    if psqlc "INSERT INTO blob SELECT repeat('x',8000)::bytea FROM generate_series(1,1000)" >/dev/null 2>&1; then st=ok; else st=err; fi
    t1=$(date +%s%3N)
    echo "$(date -u +%FT%T.%3NZ),$n,$((t1-t0)),$st" >> "$OUT/load.csv"
    sleep 0.7  # ~8 MB/s целевой WAL-rate (батч ~8MB)
  done
  ;;
watch) # <sec>: backpressure lsns/throttle + SK disk usage в CSV (тик 5 с)
  SECS="${2:?seconds}"; mkdir -p "$OUT"
  echo "ts,throttle_us,lsns,sk1_disk_bytes,sk1_limit_errors" >> "$OUT/watch.csv"
  for ((i=0; i<SECS/5; i++)); do
    TH="$(psqlc 'SELECT neon.backpressure_throttling_time()' 2>/dev/null | tr -d '[:space:]' || true)"
    LS="$(psqlc 'SELECT * FROM neon.backpressure_lsns()' 2>/dev/null | tr '|' ';' | tr -d '[:space:]' || true)"
    DU="$(timeout 15 kubectl -n $NS exec "$(sk_pod 1)" -- du -sb /data 2>/dev/null | awk '{print $1}' || true)"
    LE="$(timeout 15 kubectl -n $NS exec "$(sk_pod 1)" -- curl -s localhost:7676/metrics 2>/dev/null | grep -i 'wal_storage_limit' | grep -v '^#' | awk '{print $2}' | head -1 || true)"
    echo "$(date -u +%FT%TZ),${TH:-NA},${LS:-NA},${DU:-NA},${LE:-0}" >> "$OUT/watch.csv"
    sleep 5
  done
  ;;
s3-stop) # в образе garage нет sh/kill — SIGSTOP с kind-ноды
  docker exec neon-stand-control-plane pkill -STOP -x garage
  echo "EVENT $(date -u +%FT%TZ) s3-stop (SIGSTOP garage)" | { mkdir -p "$OUT"; tee -a "$OUT/events.log"; }
  ;;
s3-cont)
  docker exec neon-stand-control-plane pkill -CONT -x garage
  echo "EVENT $(date -u +%FT%TZ) s3-cont" | { mkdir -p "$OUT"; tee -a "$OUT/events.log"; }
  ;;
a2) # baseline: GUC on, без аварии, 8 мин — усечение работает, троттл молчит
  with_l1; mkdir -p "$OUT"
  trap '"$0" s3-cont 2>/dev/null || true' EXIT
  "$0" watch 480 &  W=$!
  "$0" load 480
  wait $W
  echo "A2 done — смотри $OUT/{load,watch}.csv: disk пилообразный, throttle≈0"
  ;;
a) # GUC on: 2 мин фон → s3-stop → 6 мин → s3-cont → 4 мин восстановления
  with_l1; mkdir -p "$OUT"
  trap '"$0" s3-cont 2>/dev/null || true' EXIT
  "$0" watch 720 &  W=$!
  "$0" load 720 &   L=$!
  sleep 120; "$0" s3-stop
  sleep 360; "$0" s3-cont
  wait $L; wait $W
  echo "A done"
  ;;
b) # GUC off + sk-limit: s3-stop → load до hard-stop → наблюдение → s3-cont → восстановление
  with_l1; mkdir -p "$OUT"
  trap '"$0" s3-cont 2>/dev/null || true' EXIT
  "$0" watch 720 &  W=$!
  sleep 5; "$0" s3-stop
  "$0" load 480 &   L=$!
  sleep 500
  echo "EVENT $(date -u +%FT%TZ) b-recovery: s3-cont" | { mkdir -p "$OUT"; tee -a "$OUT/events.log"; }
  "$0" s3-cont
  wait $L 2>/dev/null || true
  # пост-проверка: данные читаются, вставка снова проходит
  sleep 60
  psqlc "SELECT count(*) FROM blob" | { mkdir -p "$OUT"; tee -a "$OUT/events.log"; }
  psqlc "INSERT INTO blob SELECT repeat('y',8000)::bytea FROM generate_series(1,10)" \
    && echo "EVENT $(date -u +%FT%TZ) b-write-recovered" | { mkdir -p "$OUT"; tee -a "$OUT/events.log"; }
  wait $W
  echo "B done"
  ;;
status)
  psqlc "SELECT neon.backpressure_throttling_time()" 2>/dev/null || true
  k exec "$(sk_pod 1)" -- curl -s localhost:7676/metrics | grep -E "disk_usage|limit" | grep -v '^#' | head -5
  ;;
down)
  kubectl -n $NS delete branch $CL-branch --ignore-not-found
  kubectl -n $NS delete project $CL-project --ignore-not-found
  for id in 1 2 3; do kubectl -n $NS delete safekeeper $CL-sk-$id --ignore-not-found; done
  kubectl -n $NS delete pageserver $CL-ps --ignore-not-found
  kubectl -n $NS delete cluster $CL --ignore-not-found
  kubectl -n $NS delete pvc -l app=safekeeper 2>/dev/null | grep $CL || true
  echo "down"
  ;;
*) echo "usage: $0 up|guc-on|guc-off|sk-limit|load|watch|s3-stop|s3-cont|a2|a|b|status|down" >&2; exit 2 ;;
esac
