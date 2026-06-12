#!/usr/bin/env bash
# 1.8/D.13 — replenish_time тёплого пула по компонентам + прото-пул (план docs/plans/1.8.md).
# Подкоманды: prep | spawn <name> | empty-wait <name> | claim <name> <timeline> |
#             replenish-series N | pool <λ> <dur_s> | starve | report | down
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
export PATH="$HOME/.local/bin:$PATH"

NS=neon
CL=tlc                          # живой кластер 1.6 (PS 31 + 3 SK)
OUT="${OUT:-out}"
PF=18090                        # storcon pf кластера tlc (run.sh pf из tlcost)
COMPUTE_IMG="${E2E_COMPUTE_IMAGE_V17:-localhost:5000/neon-compute-node-v17:8f60b04}"
KEYS="$OUT/keys"

k() { kubectl -n $NS "$@"; }
with_l1() { exec {l1}>/var/lock/neon-stand.lock; flock -w 120 "$l1" || { echo "ERROR: стенд-лок занят" >&2; exit 1; }; }
ms() { date +%s%3N; }
sc() { curl -sf -m 60 -H 'Content-Type: application/json' "$@"; }
newid() { head -c16 /dev/urandom | xxd -p; }
ev() { mkdir -p "$OUT"; echo "EVENT $(date -u +%FT%T.%3NZ) $*" | tee -a "$OUT/events.log"; }

pod_yaml() { # $1=name
  cat <<EOF
apiVersion: v1
kind: Pod
metadata:
  name: $1
  namespace: $NS
  labels: {pool: "1"}
spec:
  restartPolicy: Never
  containers:
  - name: compute
    image: $COMPUTE_IMG
    command: ["/bin/sh","-c"]
    args:
    - mkdir -p /tmp/pgdata && /usr/local/bin/compute_ctl --pgdata /tmp/pgdata
      --compute-id $1 --config /cfg/empty-config.json --pgbin /usr/local/bin/postgres
      --connstr "postgresql://cloud_admin:@0.0.0.0:55433/postgres"
    ports: [{containerPort: 3080},{containerPort: 55433}]
    volumeMounts: [{name: cfg, mountPath: /cfg, readOnly: true}]
  volumes:
  - name: cfg
    configMap: {name: pool-empty-config}
EOF
}

podip() { k get pod "$1" -o jsonpath='{.status.podIP}' 2>/dev/null; }
pscurl() { # curl из pageserver-пода (в compute-образе нет curl)
  timeout 15 kubectl -n $NS exec -i tlc-pageserver-31-0 -c pageserver -- curl -s "$@"
}
cstat() { # /status пода $1 (все маршруты compute_ctl за JWT — токен per compute-id)
  local ip tok; ip=$(podip "$1"); [ -n "$ip" ] || { echo na; return; }
  tok=$(./poolctl/poolctl -mode token -out "$KEYS" -compute-id "$1" 2>/dev/null) || { echo na; return; }
  pscurl -H "Authorization: Bearer $tok" "http://$ip:3080/status" 2>/dev/null | python3 -c "import json,sys; print(json.load(sys.stdin).get('status',''))" 2>/dev/null || echo na
}

case "${1:-}" in
prep)
  mkdir -p "$OUT"
  ./poolctl/poolctl -mode keys -out "$KEYS"
  kubectl -n $NS create configmap pool-empty-config --from-file=empty-config.json="$KEYS/empty-config.json" \
    --dry-run=client -o yaml | k apply -f - >/dev/null
  # prepull-DS (образ уже на узле — ассертим присутствие; компонент pull публикуется как ≈0/вырожден)
  cat <<EOF | kubectl apply -f - >/dev/null
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: pool-prepull, namespace: $NS, labels: {pool: "1"}}
spec:
  selector: {matchLabels: {app: pool-prepull}}
  template:
    metadata: {labels: {app: pool-prepull, pool: "1"}}
    spec:
      containers: [{name: hold, image: $COMPUTE_IMG, command: ["sleep","infinity"]}]
EOF
  k rollout status ds/pool-prepull --timeout=300s >/dev/null && ev "prepull-DS ready (image present)"
  # tenant + 6 таймлайнов через storcon tlc
  TID=$(newid)
  sc -X POST "http://127.0.0.1:$PF/v1/tenant" -d "{\"new_tenant_id\":\"$TID\"}" >/dev/null
  echo "$TID" > "$OUT/tenant.txt"; : > "$OUT/timelines.txt"
  for i in 1 2 3 4 5 6; do
    TLID=$(newid)
    sc -X POST "http://127.0.0.1:$PF/v1/tenant/$TID/timeline" -d "{\"new_timeline_id\":\"$TLID\",\"pg_version\":17}" >/dev/null
    echo "$TLID" >> "$OUT/timelines.txt"
    sleep 1.2 # лимитер 10 rps/тенант (урок 1.6) + bootstrap initdb небыстр
  done
  ev "prep: tenant $TID + 6 bootstrap-таймлайнов"
  ;;
spawn) # $1: имя; печатает t_create_ms
  NAME="${2:?name}"
  T0=$(ms)
  pod_yaml "$NAME" | k apply -f - >/dev/null
  echo "$T0"
  ;;
empty-wait) # $1: имя; CSV-строка компонент до Empty
  NAME="${2:?name}"; T0="${3:?t_create_ms}"
  EWDL=$(( $(date +%s) + 180 )) # дедлайн: упавший под не должен держать вейтера 20+ мин (урок 1.8)
  while [ "$(date +%s)" -lt "$EWDL" ]; do
    [ "$(cstat "$NAME")" = "empty" ] && break
    sleep 0.2
  done
  TE=$(ms)
  COND=$(k get pod "$NAME" -o jsonpath='{range .status.conditions[*]}{.type}={.lastTransitionTime}{"\n"}{end}')
  SCHED=$(echo "$COND" | awk -F= '$1=="PodScheduled"{print $2}')
  READY=$(echo "$COND" | awk -F= '$1=="ContainersReady"{print $2}')
  S_MS=$(date -d "$SCHED" +%s%3N 2>/dev/null || echo "$T0")
  R_MS=$(date -d "$READY" +%s%3N 2>/dev/null || echo "$TE")
  echo "$NAME,$T0,$((S_MS-T0)),$((R_MS-S_MS)),$((TE-R_MS)),$((TE-T0))"
  ;;
claim) # $1 имя, $2 timeline; CSV: claim-компоненты
  NAME="${2:?name}"; TLID="${3:?timeline}"
  TID=$(cat "$OUT/tenant.txt")
  TOK=$(./poolctl/poolctl -mode token -out "$KEYS" -compute-id "$NAME")
  ./poolctl/poolctl -mode payload -out "$KEYS" -tenant "$TID" -timeline "$TLID" \
    -cluster $CL -ps "$CL-pageserver-31.neon:6400" > /tmp/pool-payload.json
  IP=$(podip "$NAME")
  T0=$(ms)
  pscurl -X POST -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
    -d @- "http://$IP:3080/configure" < /tmp/pool-payload.json >/dev/null
  for i in $(seq 1 300); do
    [ "$(cstat "$NAME")" = "running" ] && break
    sleep 0.2
  done
  TR=$(ms)
  OUT1=$(timeout 20 kubectl -n $NS exec "$NAME" -- psql -p 55433 -U cloud_admin -d postgres -tAc "SELECT 1" 2>/dev/null || echo ERR)
  TS=$(ms)
  MET=$(pscurl -H "Authorization: Bearer $TOK" "http://$IP:3080/metrics.json" 2>/dev/null || echo '{}')
  python3 - "$NAME" "$T0" "$TR" "$TS" "$OUT1" "$MET" <<'PYEOF'
import json, sys
name, t0, tr, ts, sel = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4]), sys.argv[5]
try:
    m = json.loads(sys.argv[6])
except Exception:
    m = {}
mm = m if isinstance(m, dict) else {}
g = lambda k: mm.get(k, "NA")
print(f"{name},{tr-t0},{ts-tr},{sel.strip()},{g('wait_for_spec_ms')},{g('sync_safekeepers_ms')},{g('basebackup_ms')},{g('start_postgres_ms')},{g('total_startup_ms')}")
PYEOF
  ;;
replenish-series) # N последовательных спавнов до Empty + один claim-замер на каждом 5-м
  N="${2:-15}"; with_l1; mkdir -p "$OUT"
  echo "pod,t0,sched_ms,ready_ms,ctl_empty_ms,total_replenish_ms" > "$OUT/replenish.csv"
  echo "pod,configure_to_running_ms,running_to_select1_ms,select1,wait_for_spec_ms,sync_sk_ms,basebackup_ms,start_pg_ms,total_startup_ms" > "$OUT/claim.csv"
  mapfile -t TLS < "$OUT/timelines.txt"
  for i in $(seq 1 "$N"); do
    NAME="pool-r$i"
    T0=$(./run.sh spawn "$NAME")
    ./run.sh empty-wait "$NAME" "$T0" >> "$OUT/replenish.csv"
    if [ $((i % 5)) -eq 0 ]; then
      TL="${TLS[$(( (i/5-1) % ${#TLS[@]} ))]}"
      ./run.sh claim "$NAME" "$TL" >> "$OUT/claim.csv"
    fi
    k delete pod "$NAME" --wait=false >/dev/null
    sleep 2
  done
  python3 - <<'PYEOF'
import csv
rows=list(csv.DictReader(open('out/replenish.csv')))
for col in ("sched_ms","ready_ms","ctl_empty_ms","total_replenish_ms"):
    v=sorted(int(r[col]) for r in rows)
    print(f"  {col}: p50={v[len(v)//2]} p99={v[int(len(v)*.99)]} max={v[-1]}")
print(open('out/claim.csv').read())
PYEOF
  ;;
pool) # прото-пул: λ wake/с, dur сек; target по формуле от replenish_p99
  LAM="${2:?lambda}"; DUR="${3:?dur_s}"; with_l1; mkdir -p "$OUT"
  RP99=$(python3 -c "
import csv
v=sorted(int(r['total_replenish_ms']) for r in csv.DictReader(open('out/replenish.csv')))
print(v[int(len(v)*.99)]/1000)")
  if [ -n "${TGT_OVERRIDE:-}" ]; then
    TGT="$TGT_OVERRIDE"; SRC="override"
  else
    TGT=$(python3 -c "import math; print(max(1, math.ceil($LAM * $RP99 * 1.5)))"); SRC="формула-наив"
  fi
  ev "pool: λ=$LAM rps, replenish_p99=${RP99}s → target=$TGT ($SRC)"
  POOLCSV="$OUT/pool-$LAM-t$TGT.csv"
  echo "ts,arrival_ms,event,pool_depth,latency_ms" > "$POOLCSV"
  mapfile -t TLS < "$OUT/timelines.txt"
  IDX=0; SEQ=0
  set +u  # bash 5.2: ${#assoc[@]} на пустом массиве падает под -u (первый wake до готовности пула)
  declare -A POOL CONSUMED  # ready / потреблённые
  spawnN() { local n="pool-p$((++SEQ))"; T0=$(./run.sh spawn "$n"); ( ./run.sh empty-wait "$n" "$T0" >/dev/null; echo "$n" >> /tmp/pool-ready.txt ) & }
  : > /tmp/pool-ready.txt
  for _ in $(seq 1 "$TGT"); do spawnN; done
  END=$(( $(date +%s) + DUR ))
  python3 -c "
import random, time, sys
random.seed(11)
end=time.time()+$DUR
while time.time()<end:
    time.sleep(random.expovariate($LAM))
    print(int(time.time()*1000), flush=True)" | while read -r WTS; do
    # подобрать готовый под
    while read -r p; do
      [ -n "${CONSUMED[$p]:-}" ] && continue
      POOL[$p]=1
    done < /tmp/pool-ready.txt
    PICK=""
    if [ "${#POOL[@]}" -gt 0 ]; then
      for p in "${!POOL[@]}"; do PICK=$p; break; done
    fi
    DEPTH=${#POOL[@]}
    if [ -z "$PICK" ]; then
      echo "$(date -u +%FT%TZ),$WTS,STARVATION,0," >> "$POOLCSV"; ev "pool λ=$LAM t=$TGT: ГОЛОДАНИЕ"
      continue
    fi
    unset "POOL[$PICK]"; CONSUMED[$PICK]=1
    TL="${TLS[$((IDX % ${#TLS[@]}))]}"; IDX=$((IDX+1))
    T0=$(ms)
    ./run.sh claim "$PICK" "$TL" >> "$OUT/claim.csv" || true
    T1=$(ms)
    echo "$(date -u +%FT%TZ),$WTS,wake,$DEPTH,$((T1-T0))" >> "$POOLCSV"
    k delete pod "$PICK" --wait=false >/dev/null 2>&1 || true
    spawnN  # replenish
  done
  wait || true
  k delete pod -l pool=1 --field-selector=status.phase!=Running --wait=false 2>/dev/null || true
  grep -c STARVATION "$POOLCSV" | xargs -I{} echo "pool λ=$LAM target=$TGT: голоданий {} (wakes: $(grep -c ',wake,' "$POOLCSV"))"
  ;;
starve) # негатив: λ заведомо выше replenish-пропускной (target занижен вручную до 1)
  with_l1
  ev "starve: λ=1.0 при target=1 — голодание обязано наступить"
  # упрощённо: один под в пуле, клеймы раз в секунду ×10 — после первого клейма пул пуст ~replenish-время
  NAME="pool-s1"; T0=$(./run.sh spawn "$NAME"); ./run.sh empty-wait "$NAME" "$T0" >/dev/null
  mapfile -t TLS < "$OUT/timelines.txt"
  ST=0
  for i in $(seq 1 6); do
    if [ "$(cstat "pool-s$i" 2>/dev/null)" = "empty" ]; then
      ./run.sh claim "pool-s$i" "${TLS[$((i % ${#TLS[@]}))]}" >/dev/null || true
      k delete pod "pool-s$i" --wait=false >/dev/null 2>&1
    else
      ST=$((ST+1)); ev "starve: клейм $i — пула нет (голодание)"
    fi
    NEXT="pool-s$((i+1))"; TN=$(./run.sh spawn "$NEXT") &
    sleep 1
  done
  echo "starve: голоданий $ST из 6 (ожидаемо >0)"
  k delete pod -l pool=1 --wait=false >/dev/null 2>&1 || true
  ;;
report)
  python3 - <<'PYEOF'
import csv, glob
print("=== REPLENISH (create→empty) ===")
rows=list(csv.DictReader(open('out/replenish.csv')))
for col in ("sched_ms","ready_ms","ctl_empty_ms","total_replenish_ms"):
    v=sorted(int(r[col]) for r in rows)
    print(f"  {col}: n={len(v)} p50={v[len(v)//2]} p99={v[int(len(v)*.99)]}")
print("=== CLAIM (configure→SELECT1, компоненты compute_ctl) ===")
for r in csv.DictReader(open('out/claim.csv')):
    print(" ", r)
for f in sorted(glob.glob('out/pool-*.csv')):
    rows=list(csv.DictReader(open(f)))
    wakes=[int(r['latency_ms']) for r in rows if r['event']=='wake' and r['latency_ms']]
    st=sum(1 for r in rows if r['event']=='STARVATION')
    if wakes:
        wakes.sort()
        print(f"=== {f}: wakes={len(wakes)} голоданий={st} wake p50={wakes[len(wakes)//2]}ms max={wakes[-1]}ms")
PYEOF
  ;;
down)
  k delete pod,ds,configmap -l pool=1 --wait=false 2>/dev/null || true
  k delete configmap pool-empty-config --ignore-not-found
  echo "pool-объекты удалены (tlc живёт — soak)"
  ;;
*) echo "usage: $0 prep|spawn|empty-wait|claim|replenish-series|pool|starve|report|down" >&2; exit 2 ;;
esac
