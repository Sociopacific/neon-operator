#!/usr/bin/env bash
# 1.7 — поднять сессионный GKE-кластер. usage: up.sh <nodes-total> [dpv2|calico]
# Зональный CP (free tier) + multi-zonal ноды (3 зоны), Spot, приватные ноды + Cloud NAT.
# ЖЁСТКИЙ ЛИМИТ ЖИЗНИ: каждый кластер получает дедлайн (LIFETIME сек, по умолч. 2 ч) — отдельный
# detached-таймер сносит его принудительно, плюс cron-бэкстоп (autostop.sh) читает тот же дедлайн.
set -euo pipefail
cd "$(dirname "$0")"; source ./env.sh
NODES_TOTAL=${1:?nodes-total}; VARIANT=${2:-dpv2}
LIFETIME=${LIFETIME:-7200}   # макс. жизнь кластера в секундах (override: LIFETIME=10800 up.sh ...)
[ "$VARIANT" = calico ] && CLUSTER=cw-calico
PER_ZONE=$(( (NODES_TOTAL + 2) / 3 ))   # num-nodes у GKE — ПЕР-ЗОННЫЙ
VCPU_PER_NODE=$([ "$MACHINE" = e2-standard-4 ] && echo 4 || echo 2)
NEED_VCPU=$(( PER_ZONE * 3 * VCPU_PER_NODE ))

exec 9>/tmp/cloudweek.lock; flock -n 9 || { echo "другая сессия держит lock"; exit 1; }

# ассерт квоты ДО создания (edge-кейс №2 плана)
read -r LIMIT USAGE < <(gcloud compute regions describe $REGION \
  --format="value(quotas.filter(metric:E2_CPUS).extract(limit,usage).flatten())" | tr ';' ' ')
AVAIL=$(echo "$LIMIT $USAGE" | awk '{print int($1-$2)}')
[ "$NEED_VCPU" -le "$AVAIL" ] || { echo "квота E2_CPUS: надо $NEED_VCPU, доступно $AVAIL — стоп"; exit 1; }

# ассерт диск-квоты (pd-standard → DISKS_TOTAL_GB). Урок инцидента: pd-balanced бил в SSD_TOTAL_GB=500
NEED_DISK=$(( PER_ZONE * 3 * ${DISK_GB_PER_NODE:-32} ))
read -r DLIM DUSE < <(gcloud compute regions describe $REGION \
  --format="value(quotas.filter(metric:DISKS_TOTAL_GB).extract(limit,usage).flatten())" | tr ';' ' ')
DAVAIL=$(echo "$DLIM $DUSE" | awk '{print int($1-$2)}')
[ "$NEED_DISK" -le "$DAVAIL" ] || { echo "квота DISKS_TOTAL_GB: надо $NEED_DISK, доступно $DAVAIL — стоп"; exit 1; }

# мой публичный IP — в master authorized networks (запасной путь к CP помимо DNS-endpoint)
MYIP=$(curl -s --max-time 10 https://ifconfig.me || echo "")
AUTHNET=""; [ -n "$MYIP" ] && AUTHNET="--enable-master-authorized-networks --master-authorized-networks ${MYIP}/32"

CNI_FLAGS="--enable-dataplane-v2"
[ "$VARIANT" = calico ] && CNI_FLAGS="--enable-network-policy"   # legacy Calico/iptables — деградационная точка rfc:400

echo "[up $(date +%T)] create $CLUSTER: ${PER_ZONE}/зона × 3 зоны ($NEED_VCPU vCPU, $MACHINE, $VARIANT); TTL=${LIFETIME}s"
gcloud container clusters create "$CLUSTER" \
  --project $PROJECT --zone $ZONE --node-locations $NODE_LOCATIONS \
  --release-channel $CHANNEL --machine-type $MACHINE --spot $DISK \
  --num-nodes $PER_ZONE --enable-ip-alias --enable-private-nodes \
  --enable-dns-access $AUTHNET \
  $CNI_FLAGS \
  --metadata disable-legacy-endpoints=true \
  --logging=SYSTEM --monitoring=SYSTEM \
  --quiet

# Cloud NAT — мелкие сторонние образы (quay.io-пробники kube-burner); AR идёт через Private Google Access
gcloud compute routers create cw-router --project $PROJECT --region $REGION --network default --quiet 2>/dev/null || true
gcloud compute routers nats create cw-nat --project $PROJECT --region $REGION --router cw-router \
  --auto-allocate-nat-external-ips --nat-all-subnet-ip-ranges --quiet 2>/dev/null || true

# DNS-endpoint (IAM-гейтед, IP-независимо) — стабильнее IP-endpoint при приватных нодах
gcloud container clusters get-credentials "$CLUSTER" --zone $ZONE --project $PROJECT --dns-endpoint
kubectl get nodes -o wide | head -20

mkdir -p out
# --- жёсткий лимит жизни: дедлайн-файл (для cron-бэкстопа, переживает ребут) + detached force-delete
DEADLINE=$(( $(date +%s) + LIFETIME ))
echo "$DEADLINE" > "out/$CLUSTER.deadline"
setsid bash -c "
  exec 9>&-   # сбросить унаследованный flock-fd, иначе таймер держит lock всю свою жизнь
  sleep $LIFETIME
  if gcloud container clusters describe '$CLUSTER' --zone $ZONE --project $PROJECT >/dev/null 2>&1; then
    gcloud container clusters delete '$CLUSTER' --zone $ZONE --project $PROJECT --quiet \
      && echo \"[$(date +%T)] AUTO-DELETE $CLUSTER по TTL ${LIFETIME}s\" >> out/autostop.log
  fi
  rm -f 'out/$CLUSTER.deadline' 'out/$CLUSTER.ttl.pid'
" >/dev/null 2>&1 &
echo $! > "out/$CLUSTER.ttl.pid"

# учёт: открыть строку леджера (закрывает down.sh)
echo "$CLUSTER,$MACHINE,$((PER_ZONE*3)),$(date +%s),OPEN" >> "$LEDGER"
echo "[up $(date +%T)] готово. Жёсткий снос в $(date -d @$DEADLINE +%H:%M) (TTL ${LIFETIME}s) — раньше: ./down.sh $VARIANT"
