#!/usr/bin/env bash
# 1.3/D.4 — оркестрация замера stall при миграции шарда (план docs/plans/1.3.md).
# Подкоманды: up | seed | pf | prep-secondary | warm <node> | migrate <node> [immediate] |
#             s1 | s2 | s3 | s4 | report | down
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
export PATH="$HOME/.local/bin:$PATH"

NS=neon
CL=shmig
OUT="${OUT:-out}"
PF_PORT=18080
NEON_IMAGE="${E2E_NEON_IMAGE:-localhost:5000/neon-storage:8f60b04@sha256:dc8b9d1df446b08b4f2cde1fe6a8e888134def9e65ec1c128b8a68fc03ee0ea3}"
COMPUTE_IMAGE_TMPL="${E2E_COMPUTE_IMAGE:-localhost:5000/neon-compute-node-v%d:8f60b04}"
ROWS=300000

k() { kubectl -n $NS "$@"; }
with_l1() { exec {l1}>/var/lock/neon-stand.lock; flock -w 120 "$l1" || { echo "ERROR: стенд-лок занят" >&2; exit 1; }; }
compute_pod() { k get pods --field-selector=status.phase=Running -o name | grep "$CL-branch" | head -1 | cut -d/ -f2; }
tenant_id() { k get project $CL-project -o jsonpath='{.spec.tenantId}'; }
ev() { mkdir -p "$OUT"; echo "EVENT $(date -u +%FT%T.%3NZ) $*" | tee -a "$OUT/events.log"; }

psqlc() {
  timeout 30 kubectl -n $NS exec "$(compute_pod)" -- psql -p 55433 -U cloud_admin -d postgres -tAc "$1"
}

scurl() { # storcon API через port-forward (pf обязан бежать)
  curl -sf -m 30 -H 'Content-Type: application/json' "$@"
}

attached_node() { # текущий attached node_id тенанта
  scurl "http://127.0.0.1:$PF_PORT/control/v1/tenant/$(tenant_id)" | python3 -c "
import json,sys
d=json.load(sys.stdin)
sh=d['shards'][0]
print(sh.get('node_attached'))"
}

case "${1:-}" in
up)
  k get secret cluster-e2e-bucket-creds -o json | \
    python3 -c "import json,sys; s=json.load(sys.stdin); s['metadata']={'name':'$CL-bucket-creds','namespace':'$NS'}; print(json.dumps(s))" | k apply -f - >/dev/null
  k exec deploy/storage-db-e2e -- psql -U postgres -tAc "SELECT 1 FROM pg_database WHERE datname='${CL}_storcon'" | grep -q 1 || \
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
EOF
  for psid in 21 22; do
    cat <<EOF | kubectl apply -f -
apiVersion: neon.oltp.molnett.org/v1alpha1
kind: Pageserver
metadata: {name: $CL-ps-$psid, namespace: $NS}
spec:
  id: $psid
  cluster: $CL
  bucketCredentialsSecret: {name: $CL-bucket-creds, namespace: $NS}
  storageConfig: {size: 10Gi}
EOF
  done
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
  k rollout status deploy/$CL-storage-controller --timeout=300s 2>/dev/null || true
  for s in $CL-safekeeper-1 $CL-safekeeper-2 $CL-safekeeper-3 $CL-pageserver-21 $CL-pageserver-22; do
    k rollout status sts/$s --timeout=300s 2>/dev/null || echo "  (sts $s не готов)"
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
  for i in $(seq 1 60); do
    p="$(compute_pod || true)"; [ -n "$p" ] && break; sleep 5
  done
  sleep 10
  psqlc "SELECT 1" >/dev/null && echo "OK: кластер $CL жив"
  ;;
seed) # несжимаемый payload (урок 1.2-F7c): ~300MB за пределами shared_buffers
  psqlc "CREATE TABLE IF NOT EXISTS stall (id int PRIMARY KEY, v text)" >/dev/null
  psqlc "CREATE TABLE IF NOT EXISTS stall_w (id bigserial PRIMARY KEY, v text)" >/dev/null
  for c in $(seq 0 9); do
    psqlc "INSERT INTO stall SELECT g, md5(g::text)||md5((g*7)::text)||md5((g*13)::text)||md5((g*29)::text)||md5((g*31)::text)||md5((g*37)::text)||md5((g*41)::text)||md5((g*43)::text)||md5((g*47)::text)||md5((g*53)::text)||md5((g*59)::text)||md5((g*61)::text)||md5((g*67)::text)||md5((g*71)::text)||md5((g*73)::text)||md5((g*79)::text)||md5((g*83)::text)||md5((g*89)::text)||md5((g*97)::text)||md5((g*101)::text)||md5((g*103)::text)||md5((g*107)::text)||md5((g*109)::text)||md5((g*113)::text)||md5((g*127)::text)||md5((g*131)::text)||md5((g*137)::text)||md5((g*139)::text)||md5((g*149)::text)||md5((g*151)::text) FROM generate_series($((c*30000+1)), $(((c+1)*30000))) g ON CONFLICT DO NOTHING" >/dev/null
    echo "  seed chunk $((c+1))/10"
  done
  psqlc "SELECT pg_size_pretty(pg_total_relation_size('stall'))"
  ;;
pf) # port-forward storcon (фон; вызывающий должен убить)
  kubectl -n $NS port-forward svc/$CL-storage-controller $PF_PORT:8080 >/dev/null 2>&1 &
  echo $! > /tmp/shmig-pf.pid
  sleep 2
  scurl "http://127.0.0.1:$PF_PORT/control/v1/node" | python3 -c "import json,sys; [print(' node', n['id'], n['availability']) for n in json.load(sys.stdin)]"
  ;;
prep-secondary)
  TID=$(tenant_id)
  scurl -X PUT "http://127.0.0.1:$PF_PORT/control/v1/tenant/$TID/policy" -d '{"placement":{"Attached":1}}' && ev "policy Attached(1)"
  scurl -X PUT "http://127.0.0.1:$PF_PORT/v1/tenant/config" -d "{\"tenant_id\":\"$TID\",\"heatmap_period\":\"30s\"}" && ev "heatmap_period=30s"
  ;;
warm) # <node>: форс-прогрев secondary на ноде + ожидание
  NODE="${2:?node id}"; TID=$(tenant_id)
  # форс-выгрузка heatmap с attached PS
  ATT=$(attached_node)
  k exec $CL-pageserver-$ATT-0 -- curl -sf -m 60 -X POST "localhost:9898/v1/tenant/$TID/heatmap_upload" >/dev/null && ev "heatmap uploaded from ps-$ATT"
  k exec $CL-pageserver-$NODE-0 -- curl -sf -m 300 -X POST "localhost:9898/v1/tenant/$TID/secondary/download?wait_ms=240000" && ev "secondary on ps-$NODE downloaded"
  ;;
migrate) # <dest-node> [immediate]
  NODE="${2:?dest node id}"; MODE="${3:-graceful}"; TID=$(tenant_id)
  PREWARM=true; [ "$MODE" = "immediate" ] && PREWARM=false
  ev "migrate-request dest=$NODE mode=$MODE"
  scurl -X PUT "http://127.0.0.1:$PF_PORT/control/v1/tenant/$TID/migrate" \
    -d "{\"tenant_shard_id\":\"$TID\",\"node_id\":$NODE,\"migration_config\":{\"prewarm\":$PREWARM,\"override_scheduler\":true}}" >/dev/null
  for i in $(seq 1 120); do
    [ "$(attached_node)" = "$NODE" ] && { ev "migrate-attached dest=$NODE"; break; }
    sleep 1
  done
  ;;
s1|s2) # 5 миграций туда-обратно: s1 graceful (secondary прогрет), s2 immediate
  MODE=graceful; [ "$1" = "s2" ] && MODE=immediate
  with_l1; mkdir -p "$OUT"
  kubectl -n $NS port-forward svc/$CL-branch-postgres 15433:55433 >/dev/null 2>&1 &  PGPF=$!
  trap 'kill $PGPF 2>/dev/null || true' EXIT
  sleep 2
  DSN="postgres://cloud_admin@127.0.0.1:15433/postgres"
  ./shardmig -dsn "$DSN" -duration 9m -out "$OUT" -label "$1" -rows $ROWS &  CLIENT=$!
  sleep 30
  for i in 1 2 3 4 5; do
    CUR=$(attached_node); DEST=21; [ "$CUR" = "21" ] && DEST=22
    [ "$MODE" = "graceful" ] || ./run.sh warm $DEST || true
    ./run.sh migrate $DEST $MODE
    sleep 60
  done
  wait $CLIENT
  ;;
s3) # worst: immediate на ноду БЕЗ secondary (policy Attached(0) → нет тёплой копии)
  with_l1; mkdir -p "$OUT"
  TID=$(tenant_id)
  scurl -X PUT "http://127.0.0.1:$PF_PORT/control/v1/tenant/$TID/policy" -d '{"placement":{"Attached":0}}' && ev "policy Attached(0) — без secondary"
  sleep 20
  kubectl -n $NS port-forward svc/$CL-branch-postgres 15433:55433 >/dev/null 2>&1 &  PGPF=$!
  trap 'kill $PGPF 2>/dev/null || true' EXIT
  sleep 2
  DSN="postgres://cloud_admin@127.0.0.1:15433/postgres"
  ./shardmig -dsn "$DSN" -duration 7m -out "$OUT" -label s3 -rows $ROWS &  CLIENT=$!
  sleep 30
  for i in 1 2; do
    CUR=$(attached_node); DEST=21; [ "$CUR" = "21" ] && DEST=22
    ./run.sh migrate $DEST immediate
    sleep 150  # хвост восстановления холодного кэша
  done
  wait $CLIENT
  scurl -X PUT "http://127.0.0.1:$PF_PORT/control/v1/tenant/$TID/policy" -d '{"placement":{"Attached":1}}' && ev "policy восстановлена Attached(1)"
  ;;
s4) # negative: notify-приёмник (manager) недоступен → миграция обязана остановиться ДО cutover
  with_l1; mkdir -p "$OUT"
  ev "s4: scale manager 0"
  kubectl -n $NS scale deploy/neon-controller-manager --replicas=0
  kubectl -n $NS wait --for=delete pod -l control-plane=controller-manager --timeout=60s 2>/dev/null || sleep 15
  CUR=$(attached_node); DEST=21; [ "$CUR" = "21" ] && DEST=22
  ev "s4: migrate dest=$DEST при недоступном notify"
  TID=$(tenant_id)
  scurl -X PUT "http://127.0.0.1:$PF_PORT/control/v1/tenant/$TID/migrate" \
    -d "{\"tenant_shard_id\":\"$TID\",\"node_id\":$DEST,\"migration_config\":{\"prewarm\":false,\"override_scheduler\":true}}" >/dev/null || ev "s4: migrate API вернул ошибку (тоже валидный исход)"
  sleep 45
  ATT=$(attached_node); ev "s4: attached=$ATT (ожидаемо НЕ $DEST либо завершится только после notify)"
  k logs deploy/$CL-storage-controller --since=2m | grep -iE "notify|compute" | tail -5 >> "$OUT/events.log" || true
  ev "s4: scale manager 1"
  kubectl -n $NS scale deploy/neon-controller-manager --replicas=1
  kubectl -n $NS rollout status deploy/neon-controller-manager --timeout=180s
  sleep 30; ev "s4: после восстановления attached=$(attached_node)"
  ;;
report)
  python3 - <<'PYEOF'
import csv, json, glob, datetime
events = []
for line in open('out/events.log'):
    p = line.split()
    if len(p) >= 3 and p[0] == 'EVENT':
        events.append((p[1], ' '.join(p[2:])))
for lbl in ['s1','s2','s3']:
    try: rows = list(csv.DictReader(open(f'out/{lbl}-ops.csv')))
    except FileNotFoundError: continue
    print(f"=== {lbl} ===")
    reqs = [e for e in events if 'migrate-request' in e[1]]
    for ts, desc in reqs:
        t0 = datetime.datetime.fromisoformat(ts.replace('Z','+00:00'))
        # окно ±90с вокруг запроса: худшая латентность и максимальный разрыв между ok-чтениями
        win = [r for r in rows if abs((datetime.datetime.fromisoformat(r['ts'].replace('Z','+00:00'))-t0).total_seconds()) < 90]
        if not win: continue
        rd = [r for r in win if r['stream']=='read' and r['status']=='ok']
        worst = max((float(r['latency_ms']) for r in win if r['status']=='ok'), default=0)
        gaps = []
        for a, b in zip(rd, rd[1:]):
            ta = datetime.datetime.fromisoformat(a['ts'].replace('Z','+00:00'))
            tb = datetime.datetime.fromisoformat(b['ts'].replace('Z','+00:00'))
            gaps.append((tb-ta).total_seconds()*1000)
        err = sum(1 for r in win if r['status']!='ok')
        print(f"  {ts} {desc}: worst-op {worst:.0f} ms; max-gap-read {max(gaps) if gaps else 0:.0f} ms; errs-in-window {err}")
    s = json.load(open(f'out/{lbl}-summary.json'))
    print("  summary:", {k: {kk: vv for kk, vv in v.items() if kk in ('ops','errs_fatal','errs_io','reconnects','p99_ms','max_ms')} for k, v in s.items()})
PYEOF
  ;;
down)
  [ -f /tmp/shmig-pf.pid ] && kill "$(cat /tmp/shmig-pf.pid)" 2>/dev/null || true
  for r in branch/$CL-branch project/$CL-project; do kubectl -n $NS delete $r --ignore-not-found; done
  for id in 1 2 3; do kubectl -n $NS delete safekeeper $CL-sk-$id --ignore-not-found; done
  kubectl -n $NS delete pageserver $CL-ps-21 $CL-ps-22 --ignore-not-found
  kubectl -n $NS delete cluster $CL --ignore-not-found
  sleep 20
  kubectl -n $NS get pvc -o name | grep $CL | xargs -r kubectl -n $NS delete 2>/dev/null || true
  echo down
  ;;
*) echo "usage: $0 up|seed|pf|prep-secondary|warm|migrate|s1|s2|s3|s4|report|down" >&2; exit 2 ;;
esac
