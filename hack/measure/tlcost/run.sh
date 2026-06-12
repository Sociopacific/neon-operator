#!/usr/bin/env bash
# 1.6/D.17 — per-timeline стоимость, archive/offload/unarchive, цепочки, policy, 10⁴-soak
# (план docs/plans/1.6.md). Всё через storcon/PS API, без операторных фич и каталога.
# Подкоманды: up | pf | mkforest K M | curve | arch-lat N | chains | mass-unarch N |
#             policy-cycle | soak-start | soak-status | soak-stop | down
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
export PATH="$HOME/.local/bin:$PATH"

NS=neon
CL=tlc
OUT="${OUT:-out}"
PF=18090
NEON_IMAGE="${E2E_NEON_IMAGE:-localhost:5000/neon-storage:8f60b04@sha256:dc8b9d1df446b08b4f2cde1fe6a8e888134def9e65ec1c128b8a68fc03ee0ea3}"
COMPUTE_IMAGE_TMPL="${E2E_COMPUTE_IMAGE:-localhost:5000/neon-compute-node-v%d:8f60b04}"

k() { kubectl -n $NS "$@"; }
with_l1() { exec {l1}>/var/lock/neon-stand.lock; flock -w 120 "$l1" || { echo "ERROR: стенд-лок занят" >&2; exit 1; }; }
sc() { curl -sf -m 60 -H 'Content-Type: application/json' "$@"; }
ms() { date +%s%3N; }
ev() { mkdir -p "$OUT"; echo "EVENT $(date -u +%FT%T.%3NZ) $*" | tee -a "$OUT/events.log"; }
newid() { head -c16 /dev/urandom | xxd -p; }

ps_pod() { echo "$CL-pageserver-31-0"; }
# метрики PS: timeline_states, RSS/fd процесса pageserver в поде
ps_snapshot() { # $1=label → CSV-строка
  local pid rss fd states ephem
  pid="$(k exec "$(ps_pod)" -c pageserver -- sh -c 'ls /proc | grep -E "^[0-9]+$" | head -1')" || pid=1
  rss="$(k exec "$(ps_pod)" -c pageserver -- awk '/^Pss:/{print $2}' /proc/1/smaps_rollup 2>/dev/null || echo NA)"
  fd="$(k exec "$(ps_pod)" -c pageserver -- sh -c 'ls /proc/1/fd | wc -l' 2>/dev/null || echo NA)"
  states="$(k exec "$(ps_pod)" -c pageserver -- curl -s localhost:9898/metrics 2>/dev/null | awk -F'[\"}]' '/^pageserver_timeline_states_count/{a[$2]+=$NF} END{o="";for(k in a)o=o k":"a[k]";";print o}' | tr -d ' ' || echo NA)"
  offl="$(k exec "$(ps_pod)" -c pageserver -- curl -s localhost:9898/metrics 2>/dev/null | awk '/^pageserver_tenant_offloaded_timelines/{s+=$2} END{print s}' || echo NA)"
  states="$states offloaded=$offl"
  skrss="$(k exec "$CL-safekeeper-1-0" -- awk '/^Pss:/{print $2}' /proc/1/smaps_rollup 2>/dev/null || echo NA)"
  skfd="$(k exec "$CL-safekeeper-1-0" -- sh -c 'ls /proc/1/fd | wc -l' 2>/dev/null || echo NA)"
  echo "$(date -u +%FT%TZ),$1,${states:-NA},${rss:-NA},${fd:-NA},${skrss:-NA},${skfd:-NA}"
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
---
apiVersion: neon.oltp.molnett.org/v1alpha1
kind: Pageserver
metadata: {name: $CL-ps, namespace: $NS}
spec:
  id: 31
  cluster: $CL
  bucketCredentialsSecret: {name: $CL-bucket-creds, namespace: $NS}
  storageConfig: {size: 20Gi}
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
  storageConfig: {size: 10Gi}
EOF
  done
  k rollout status deploy/$CL-storage-controller --timeout=300s 2>/dev/null || true
  for s in $CL-safekeeper-1 $CL-safekeeper-2 $CL-safekeeper-3 $CL-pageserver-31; do
    k rollout status sts/$s --timeout=300s 2>/dev/null || echo "  (sts $s не готов)"
  done
  echo "OK: tlc up"
  ;;
pf)
  pkill -f "port-forward svc/$CL-storage-controller" 2>/dev/null || true
  kubectl -n $NS port-forward svc/$CL-storage-controller $PF:8080 >/dev/null 2>&1 &
  echo $! > /tmp/tlc-pf.pid; sleep 2
  sc "http://127.0.0.1:$PF/control/v1/node" | python3 -c "import json,sys; [print(' node', n['id'], n['availability']) for n in json.load(sys.stdin)]"
  ;;
mktenant) # → tenant_id (Bootstrap-корень v17)
  TID=$(newid)
  sc -X POST "http://127.0.0.1:$PF/v1/tenant" -d "{\"new_tenant_id\":\"$TID\"}" >/dev/null
  ROOT=$(newid)
  sc -X POST "http://127.0.0.1:$PF/v1/tenant/$TID/timeline" \
    -d "{\"new_timeline_id\":\"$ROOT\",\"bootstrap\":{\"pg_version\":17}}" >/dev/null 2>&1 || \
  sc -X POST "http://127.0.0.1:$PF/v1/tenant/$TID/timeline" \
    -d "{\"new_timeline_id\":\"$ROOT\",\"pg_version\":17}" >/dev/null
  echo "$TID $ROOT"
  ;;
mkforest) # K тенантов × M веток; CSV времён; пишет манифест леса
  K="${2:?K}"; M="${3:?M}"; mkdir -p "$OUT"
  [ -f "$OUT/forest.csv" ] || echo "tenant,timeline,kind,ms" > "$OUT/forest.csv"
  for t in $(seq 1 "$K"); do
    read -r TID ROOT <<< "$(./run.sh mktenant)"
    echo "$TID,$ROOT,root,0" >> "$OUT/forest.csv"
    for b in $(seq 1 "$M"); do
      BID=$(newid); T0=$(ms)
      sc -X POST "http://127.0.0.1:$PF/v1/tenant/$TID/timeline" \
        -d "{\"new_timeline_id\":\"$BID\",\"ancestor_timeline_id\":\"$ROOT\"}" >/dev/null
      echo "$TID,$BID,branch,$(( $(ms) - T0 ))" >> "$OUT/forest.csv"
    done
    echo "  tenant $t/$K готов ($M веток)"
  done
  ;;
curve) # ступени attached: использовать растущий лес; снапшоты на 100/300/1000
  with_l1; mkdir -p "$OUT"
  echo "ts,label,timeline_states,ps_pss_kb,ps_fds,sk1_pss_kb,sk1_fds" > "$OUT/curve.csv"
  ps_snapshot "baseline" >> "$OUT/curve.csv"
  ./run.sh mkforest 10 9   # 10 корней + 90 веток = 100
  sleep 20; ps_snapshot "n100" >> "$OUT/curve.csv"
  ./run.sh mkforest 10 19  # +10 корней +190 = 300
  sleep 20; ps_snapshot "n300" >> "$OUT/curve.csv"
  ./run.sh mkforest 14 49  # +14 корней +686 = 1000
  sleep 30; ps_snapshot "n1000" >> "$OUT/curve.csv"
  cat "$OUT/curve.csv"
  ;;
arch-lat) # N веток: archive-API лат; фоновый offload-лаг; ручной offload; unarchive-лат
  N="${2:-20}"; with_l1; mkdir -p "$OUT"
  echo "timeline,archive_ms,offload_lag_s,manual_offload_ms,unarchive_ms" > "$OUT/archlat.csv"
  mapfile -t LINES < <(awk -F, '$3=="branch"{print $1" "$2}' "$OUT/forest.csv" | head -"$N")
  for ln in "${LINES[@]}"; do
    read -r TID TLID <<< "$ln"
    T0=$(ms)
    sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/$TLID/archival_config" -d '{"state":"Archived"}' >/dev/null
    A=$(( $(ms) - T0 ))
    # фоновый offload: поллим состояние через describe PS (timeline исчезает из активных) до 120 с
    OFFL=NA; T1=$(date +%s)
    for i in $(seq 1 24); do
      ST="$(k exec "$(ps_pod)" -c pageserver -- curl -s "localhost:9898/v1/tenant/$TID/timeline/$TLID" 2>/dev/null | head -c 100 || true)"
      if [ -z "$ST" ] || echo "$ST" | grep -qi "not found"; then OFFL=$(( $(date +%s) - T1 )); break; fi
      sleep 5
    done
    MOFF=NA
    if [ "$OFFL" = "NA" ]; then # фон не успел — ручной offload
      T2=$(ms)
      k exec "$(ps_pod)" -c pageserver -- curl -sf -X PUT "localhost:9898/v1/tenant/$TID/timeline/$TLID/offload" >/dev/null 2>&1 && MOFF=$(( $(ms) - T2 )) || MOFF=ERR
    fi
    T3=$(ms)
    sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/$TLID/archival_config" -d '{"state":"Unarchived"}' >/dev/null
    U=$(( $(ms) - T3 ))
    echo "$TLID,$A,$OFFL,$MOFF,$U" >> "$OUT/archlat.csv"
  done
  python3 - <<'PYEOF'
import csv
rows=list(csv.DictReader(open('out/archlat.csv')))
def st(k):
    v=sorted(int(r[k]) for r in rows if r[k] not in ('NA','ERR'))
    return f"{k}: n={len(v)} p50={v[len(v)//2] if v else 'NA'} max={v[-1] if v else 'NA'}"
print("ARCH-LAT:", "; ".join(st(k) for k in ("archive_ms","manual_offload_ms","unarchive_ms")))
print("  фоновый offload-лаг (с):", sorted(r['offload_lag_s'] for r in rows)[:5], "...")
PYEOF
  ;;
chains) # цепочки Branch-of-Branch глубиной 1/2/4/8: leaves-first вниз, root-first вверх
  with_l1; mkdir -p "$OUT"
  echo "depth,phase,total_ms,per_link_ms" > "$OUT/chains.csv"
  for D in 1 2 4 8; do
    read -r TID ROOT <<< "$(./run.sh mktenant)"
    PARENT=$ROOT; CHAIN=()
    for i in $(seq 1 "$D"); do
      BID=$(newid)
      sc -X POST "http://127.0.0.1:$PF/v1/tenant/$TID/timeline" \
        -d "{\"new_timeline_id\":\"$BID\",\"ancestor_timeline_id\":\"$PARENT\"}" >/dev/null
      CHAIN+=("$BID"); PARENT=$BID
    done
    # вниз: leaves-first (включая корень нельзя — у корня нет родителя-архива; архивируем цепочку)
    T0=$(ms); LINKS=()
    for ((i=${#CHAIN[@]}-1; i>=0; i--)); do
      TL=$(ms)
      sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/${CHAIN[$i]}/archival_config" -d '{"state":"Archived"}' >/dev/null
      LINKS+=($(( $(ms) - TL )))
    done
    echo "$D,archive_leaves_first,$(( $(ms) - T0 )),\"${LINKS[*]}\"" >> "$OUT/chains.csv"
    # вверх: root-first (deep-cold путь §3.6)
    T0=$(ms); LINKS=()
    for ((i=0; i<${#CHAIN[@]}; i++)); do
      TL=$(ms)
      sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/${CHAIN[$i]}/archival_config" -d '{"state":"Unarchived"}' >/dev/null
      LINKS+=($(( $(ms) - TL )))
    done
    echo "$D,unarchive_root_first,$(( $(ms) - T0 )),\"${LINKS[*]}\"" >> "$OUT/chains.csv"
    echo "  depth $D done"
  done
  cat "$OUT/chains.csv"
  ;;
neg-tree) # негатив: unarchive ребёнка при архивном родителе → 412 (предусловия дерева живые)
  read -r TID ROOT <<< "$(./run.sh mktenant)"
  B1=$(newid); B2=$(newid)
  sc -X POST "http://127.0.0.1:$PF/v1/tenant/$TID/timeline" -d "{\"new_timeline_id\":\"$B1\",\"ancestor_timeline_id\":\"$ROOT\"}" >/dev/null
  sc -X POST "http://127.0.0.1:$PF/v1/tenant/$TID/timeline" -d "{\"new_timeline_id\":\"$B2\",\"ancestor_timeline_id\":\"$B1\"}" >/dev/null
  sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/$B2/archival_config" -d '{"state":"Archived"}' >/dev/null
  sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/$B1/archival_config" -d '{"state":"Archived"}' >/dev/null
  CODE=$(curl -s -o /tmp/tlc-neg.out -w '%{http_code}' -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/$B2/archival_config" -H 'Content-Type: application/json' -d '{"state":"Unarchived"}')
  echo "neg-tree: unarchive ребёнка при архивном родителе → HTTP $CODE ($(head -c 120 /tmp/tlc-neg.out))"
  ;;
mass-unarch) # N параллельных unarchive
  N="${2:-100}"; with_l1; mkdir -p "$OUT"
  mapfile -t LINES < <(awk -F, '$3=="branch"{print $1" "$2}' "$OUT/forest.csv" | tail -"$N")
  for ln in "${LINES[@]}"; do read -r TID TLID <<< "$ln"
    sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/$TLID/archival_config" -d '{"state":"Archived"}' >/dev/null &
  done; wait
  ev "mass-unarch: $N веток заархивированы; параллельный unarchive"
  echo "timeline,ms" > "$OUT/massunarch.csv"
  T0=$(ms)
  for ln in "${LINES[@]}"; do read -r TID TLID <<< "$ln"
    ( TL=$(ms); sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/$TLID/archival_config" -d '{"state":"Unarchived"}' >/dev/null; echo "$TLID,$(( $(ms) - TL ))" >> "$OUT/massunarch.csv" ) &
  done; wait
  TOT=$(( $(ms) - T0 ))
  python3 - "$TOT" <<'PYEOF'
import csv, sys
v=sorted(int(r['ms']) for r in csv.DictReader(open('out/massunarch.csv')))
print(f"MASS-UNARCH n={len(v)}: total={sys.argv[1]}ms p50={v[len(v)//2]}ms p99={v[int(len(v)*.99)]}ms max={v[-1]}ms")
PYEOF
  ;;
policy-cycle) # Attached(1)→Secondary→Detached→Attached(1) c таймингами и полом RSS/fd
  with_l1; mkdir -p "$OUT"
  read -r TID ROOT <<< "$(./run.sh mktenant)"
  for i in $(seq 1 5); do BID=$(newid); sc -X POST "http://127.0.0.1:$PF/v1/tenant/$TID/timeline" -d "{\"new_timeline_id\":\"$BID\",\"ancestor_timeline_id\":\"$ROOT\"}" >/dev/null; done
  sleep 5
  echo "phase,ms,ps_pss_kb,ps_fds" > "$OUT/policy.csv"
  snap() { k exec "$(ps_pod)" -c pageserver -- awk '/^Pss:/{print $2}' /proc/1/smaps_rollup 2>/dev/null; }
  for PH in '{"placement":{"Attached":1}}|attached1' '{"placement":"Secondary"}|secondary' '{"placement":"Detached"}|detached' '{"placement":{"Attached":1}}|reattach'; do
    BODY="${PH%|*}"; LBL="${PH#*|}"
    T0=$(ms)
    sc -X PUT "http://127.0.0.1:$PF/control/v1/tenant/$TID/policy" -d "$BODY" >/dev/null
    # ждём установившегося placement
    for i in $(seq 1 60); do
      CODE=$(curl -s -o /tmp/tlc-pol.json -w '%{http_code}' "http://127.0.0.1:$PF/control/v1/tenant/$TID")
      # 404 = detach завершён: storcon дропнул тенанта из памяти (ревью 1.6-F2)
      [ "$CODE" = "404" ] && break
      R="$(python3 -c "import json;d=json.load(open('/tmp/tlc-pol.json'));print(d['shards'][0].get('is_reconciling'))" 2>/dev/null || echo True)"
      [ "$R" = "False" ] && break; sleep 1
    done
    echo "$LBL,$(( $(ms) - T0 )),$(snap),$(k exec "$(ps_pod)" -c pageserver -- sh -c 'ls /proc/1/fd | wc -l')" >> "$OUT/policy.csv"
  done
  cat "$OUT/policy.csv"
  ;;
chains2) # цепочки с учётом лимитера (ревью 1.6-F1): пауза 3с после создания — bucket refill
  with_l1; mkdir -p "$OUT"
  echo "depth,phase,total_ms,per_link_ms" > "$OUT/chains2.csv"
  for D in 1 2 4 8; do
    read -r TID ROOT <<< "$(./run.sh mktenant)"
    PARENT=$ROOT; CHAIN=()
    for i in $(seq 1 "$D"); do
      BID=$(newid)
      sc -X POST "http://127.0.0.1:$PF/v1/tenant/$TID/timeline"         -d "{\"new_timeline_id\":\"$BID\",\"ancestor_timeline_id\":\"$PARENT\"}" >/dev/null
      CHAIN+=("$BID"); PARENT=$BID
    done
    sleep 3 # rate-bucket refill (10 rps, burst 10)
    T0=$(ms); LINKS=()
    for ((i=${#CHAIN[@]}-1; i>=0; i--)); do
      TL=$(ms); sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/${CHAIN[$i]}/archival_config" -d '{"state":"Archived"}' >/dev/null; LINKS+=($(( $(ms) - TL )))
    done
    echo "$D,archive_leaves_first,$(( $(ms) - T0 )),\"${LINKS[*]}\"" >> "$OUT/chains2.csv"
    sleep 3
    T0=$(ms); LINKS=()
    for ((i=0; i<${#CHAIN[@]}; i++)); do
      TL=$(ms); sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/${CHAIN[$i]}/archival_config" -d '{"state":"Unarchived"}' >/dev/null; LINKS+=($(( $(ms) - TL )))
    done
    echo "$D,unarchive_root_first,$(( $(ms) - T0 )),\"${LINKS[*]}\"" >> "$OUT/chains2.csv"
  done
  cat "$OUT/chains2.csv"
  ;;
mass-unarch-distinct) # по 1 ветке из РАЗНЫХ тенантов (мимо per-tenant лимитера) — честная контензия
  with_l1; mkdir -p "$OUT"
  mapfile -t LINES < <(awk -F, '$3=="branch"' "$OUT/forest.csv" | awk -F, '!seen[$1]++ {print $1" "$2}')
  N=${#LINES[@]}
  for ln in "${LINES[@]}"; do read -r TID TLID <<< "$ln"
    sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/$TLID/archival_config" -d '{"state":"Archived"}' >/dev/null &
  done; wait; sleep 2
  echo "timeline,ms" > "$OUT/massdistinct.csv"
  T0=$(ms)
  for ln in "${LINES[@]}"; do read -r TID TLID <<< "$ln"
    ( TL=$(ms); sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/$TLID/archival_config" -d '{"state":"Unarchived"}' >/dev/null; echo "$TLID,$(( $(ms) - TL ))" >> "$OUT/massdistinct.csv" ) &
  done; wait
  TOT=$(( $(ms) - T0 ))
  python3 - "$TOT" "$N" <<'PYEOF2'
import csv, sys
v=sorted(int(r['ms']) for r in csv.DictReader(open('out/massdistinct.csv')))
print(f"MASS-DISTINCT n={len(v)} (тенантов {sys.argv[2]}): total={sys.argv[1]}ms p50={v[len(v)//2]}ms max={v[-1]}ms")
PYEOF2
  ;;
branch-marginal) # чистая ветвевая маржа: +300 веток к СУЩЕСТВУЮЩИМ корням без новых Bootstrap
  with_l1; mkdir -p "$OUT"
  ps_snapshot "before_branches" >> "$OUT/curve.csv"
  mapfile -t ROOTS < <(awk -F, '$3=="root"{print $1" "$2}' "$OUT/forest.csv" | head -10)
  for r in "${ROOTS[@]}"; do read -r TID ROOT <<< "$r"
    for b in $(seq 1 30); do BID=$(newid)
      sc -X POST "http://127.0.0.1:$PF/v1/tenant/$TID/timeline" -d "{\"new_timeline_id\":\"$BID\",\"ancestor_timeline_id\":\"$ROOT\"}" >/dev/null
    done
  done
  sleep 30; ps_snapshot "after_300_branches" >> "$OUT/curve.csv"
  tail -2 "$OUT/curve.csv"
  ;;
reclaim-start) # F3: архивируем когорту 500 веток → фон offload'ит → reclaim-снапшоты пишет монитор
  mkdir -p "$OUT"
  ps_snapshot "reclaim_before" | tee -a "$OUT/reclaim.csv"
  mapfile -t LINES < <(awk -F, '$3=="branch"{print $1" "$2}' "$OUT/forest.csv" | sed -n '200,699p')
  for ln in "${LINES[@]}"; do read -r TID TLID <<< "$ln"
    sc -X PUT "http://127.0.0.1:$PF/v1/tenant/$TID/timeline/$TLID/archival_config" -d '{"state":"Archived"}' >/dev/null || true
    sleep 0.12 # лимитер: ~8 rps на тенанта хватает (ветки группами по тенантам)
  done
  ev "reclaim: 500 веток заархивированы — ждём фоновый offload"
  nohup bash -c 'cd "'"$PWD"'"; export PATH="$HOME/.local/bin:$PATH"
    for i in $(seq 1 24); do sleep 600; ./run.sh snapshot "reclaim_t+$((i*10))min" >> out/reclaim.csv; done'     > "$OUT/reclaim.log" 2>&1 &
  echo $! > /tmp/tlc-reclaim.pid
  echo "reclaim-монитор запущен (pid $(cat /tmp/tlc-reclaim.pid)), снапшоты каждые 10 мин в reclaim.csv"
  ;;
soak-start) # фоновое создание до 10⁴ + часовой монитор; живёт ВНЕ L1
  mkdir -p "$OUT/soak"
  nohup bash -c '
    cd "'"$PWD"'"
    export PATH="$HOME/.local/bin:$PATH"
    echo "ts,total_timelines" > out/soak/created.csv
    for t in $(seq 1 90); do
      ./run.sh mkforest 1 99 >/dev/null 2>&1 || echo "$(date -u +%FT%TZ) mkforest err" >> out/soak/journal.log
      echo "$(date -u +%FT%TZ),$(( $(grep -c ",branch," out/forest.csv) + $(grep -c ",root," out/forest.csv) ))" >> out/soak/created.csv
      sleep 30
    done
    echo "$(date -u +%FT%TZ) creation finished" >> out/soak/journal.log
  ' > "$OUT/soak/create.log" 2>&1 &
  echo $! > /tmp/tlc-soak-create.pid
  nohup bash -c '
    cd "'"$PWD"'"
    export PATH="$HOME/.local/bin:$PATH"
    echo "ts,label,timeline_states,ps_pss_kb,ps_fds,sk1_pss_kb,sk1_fds" > out/soak/monitor.csv
    while true; do
      ./run.sh snapshot soak >> out/soak/monitor.csv 2>/dev/null || echo "$(date -u +%FT%TZ) snapshot err" >> out/soak/journal.log
      df -h / | tail -1 >> out/soak/disk.log
      sleep 3600
    done
  ' > "$OUT/soak/monitor.log" 2>&1 &
  echo $! > /tmp/tlc-soak-monitor.pid
  echo "soak started: create-pid $(cat /tmp/tlc-soak-create.pid), monitor-pid $(cat /tmp/tlc-soak-monitor.pid)"
  ;;
snapshot) ps_snapshot "${2:-manual}" ;;
soak-status)
  for f in create monitor; do
    PID=$(cat /tmp/tlc-soak-$f.pid 2>/dev/null || echo NA)
    kill -0 "$PID" 2>/dev/null && ST=alive || ST=dead
    echo "$f: pid=$PID $ST"
  done
  tail -2 "$OUT/soak/created.csv" 2>/dev/null; tail -2 "$OUT/soak/monitor.csv" 2>/dev/null
  ;;
soak-stop)
  for f in create monitor; do kill "$(cat /tmp/tlc-soak-$f.pid 2>/dev/null)" 2>/dev/null || true; done
  echo "soak stopped"
  ;;
down)
  [ -f /tmp/tlc-pf.pid ] && kill "$(cat /tmp/tlc-pf.pid)" 2>/dev/null || true
  "$0" soak-stop 2>/dev/null || true
  for id in 1 2 3; do kubectl -n $NS delete safekeeper $CL-sk-$id --ignore-not-found; done
  kubectl -n $NS delete pageserver $CL-ps --ignore-not-found
  kubectl -n $NS delete cluster $CL --ignore-not-found
  sleep 15
  kubectl -n $NS get pvc -o name | grep $CL | xargs -r kubectl -n $NS delete 2>/dev/null || true
  echo down
  ;;
*) echo "usage: $0 up|pf|mktenant|mkforest|curve|arch-lat|chains|neg-tree|mass-unarch|policy-cycle|soak-start|soak-status|soak-stop|snapshot|down" >&2; exit 2 ;;
esac
