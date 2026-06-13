#!/usr/bin/env bash
# 1.7 — снести сессионный кластер, выгрузив данные ДО сноса (edge-кейс №10 плана).
# usage: down.sh [dpv2|calico] [--all]   (--all: снести оба варианта + NAT/router)
set -euo pipefail
cd "$(dirname "$0")"; source ./env.sh
VARIANT=${1:-dpv2}; [ "$VARIANT" = calico ] && CLUSTER=cw-calico

snapshot() { # снимаем всё дешёвое, что исчезнет с кластером
  local c=$1 d="out/snap-$c-$(date +%m%d-%H%M)"
  mkdir -p "$d"
  kubectl get nodes -o yaml > "$d/nodes.yaml" 2>/dev/null || true
  kubectl get events -A --sort-by=.lastTimestamp > "$d/events.txt" 2>/dev/null || true
  kubectl top nodes > "$d/top-nodes.txt" 2>/dev/null || true
  echo "[down] снапшот → $d"
}

teardown() {
  local c=$1
  # отменить TTL-таймер и дедлайн-файл (ранний снос — раньше жёсткого лимита)
  # убить ВСЮ группу таймера (setsid → лидер группы), иначе sleep-потомок осиротеет и удержит lock
  [ -f "out/$c.ttl.pid" ] && { p=$(cat "out/$c.ttl.pid"); kill -- -"$p" 2>/dev/null || kill "$p" 2>/dev/null || true; rm -f "out/$c.ttl.pid"; }
  rm -f "out/$c.deadline"
  gcloud container clusters describe "$c" --zone $ZONE --project $PROJECT >/dev/null 2>&1 || { echo "[down] $c нет"; return 0; }
  gcloud container clusters get-credentials "$c" --zone $ZONE --project $PROJECT --dns-endpoint 2>/dev/null || true
  snapshot "$c"
  gcloud container clusters delete "$c" --zone $ZONE --project $PROJECT --quiet
  # закрыть строку леджера: OPEN → часы и расчётная цена
  if [ -f "$LEDGER" ]; then
    python3 - "$c" <<'EOF'
import sys, time, csv, os
ledger = os.environ['LEDGER']; c = sys.argv[1]
rows = list(csv.reader(open(ledger)))
price = {'e2-standard-2': float(os.environ['PRICE_E2S2']), 'e2-standard-4': float(os.environ['PRICE_E2S4'])}
for r in rows:
    if r[0]==c and r[4]=='OPEN':
        hrs = (time.time()-int(r[3]))/3600; nodes=int(r[2])
        cost = hrs*nodes*price.get(r[1],0.07)
        r[3]=f"{hrs:.2f}h"; r[4]=f"${cost:.2f}"
        print(f"[down] {c}: {nodes} нод × {hrs:.2f} ч ≈ ${cost:.2f}")
csv.writer(open(ledger,'w')).writerows(rows)
EOF
  fi
}

if [ "${2:-}" = "--all" ] || [ "${1:-}" = "--all" ]; then
  teardown cw; teardown cw-calico
  gcloud compute routers nats delete cw-nat --router cw-router --region $REGION --project $PROJECT --quiet 2>/dev/null || true
  gcloud compute routers delete cw-router --region $REGION --project $PROJECT --quiet 2>/dev/null || true
else
  teardown "$CLUSTER"
fi

# ассерт-пусто: ничего платного не осталось (слой «в» контроля трат)
echo "[down] остаточная проверка:"
for what in "container clusters list --format='value(name)'" \
            "compute instances list --format='value(name)'" \
            "compute disks list --format='value(name)'" \
            "compute addresses list --format='value(name)'" \
            "compute forwarding-rules list --format='value(name)'"; do
  left=$(eval gcloud $what --project $PROJECT 2>/dev/null | wc -l)
  echo "  $what → $left"
done
awk -F, '$5 ~ /^\$/ {gsub(/\$/,"",$5); s+=$5} END {printf "[down] суммарно потрачено по леджеру ≈ $%.2f\n", s}' "$LEDGER" 2>/dev/null || true
