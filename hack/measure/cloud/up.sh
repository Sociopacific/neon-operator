#!/usr/bin/env bash
# 1.7 — поднять сессионный GKE-кластер. usage: up.sh <nodes-total> [dpv2|calico]
# Зональный CP (free tier) + multi-zonal ноды (3 зоны), Spot, приватные ноды + Cloud NAT.
set -euo pipefail
cd "$(dirname "$0")"; source ./env.sh
NODES_TOTAL=${1:?nodes-total}; VARIANT=${2:-dpv2}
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

CNI_FLAGS="--enable-dataplane-v2"
[ "$VARIANT" = calico ] && CNI_FLAGS="--enable-network-policy"   # legacy Calico/iptables — деградационная точка rfc:400

echo "[up $(date +%T)] create $CLUSTER: ${PER_ZONE}/зона × 3 зоны ($NEED_VCPU vCPU, $MACHINE, $VARIANT)"
gcloud container clusters create "$CLUSTER" \
  --project $PROJECT --zone $ZONE --node-locations $NODE_LOCATIONS \
  --release-channel $CHANNEL --machine-type $MACHINE --spot $DISK \
  --num-nodes $PER_ZONE --enable-ip-alias --enable-private-nodes \
  $CNI_FLAGS \
  --metadata disable-legacy-endpoints=true \
  --logging=SYSTEM --monitoring=SYSTEM \
  --quiet

# Cloud NAT — мелкие сторонние образы (quay.io-пробники kube-burner); AR идёт через Private Google Access
gcloud compute routers create cw-router --project $PROJECT --region $REGION --network default --quiet 2>/dev/null || true
gcloud compute routers nats create cw-nat --project $PROJECT --region $REGION --router cw-router \
  --auto-allocate-nat-external-ips --nat-all-subnet-ip-ranges --quiet 2>/dev/null || true

gcloud container clusters get-credentials "$CLUSTER" --zone $ZONE --project $PROJECT
kubectl get nodes -o wide | head -20

# учёт: открыть строку леджера (закрывает down.sh)
mkdir -p out; echo "$CLUSTER,$MACHINE,$((PER_ZONE*3)),$(date +%s),OPEN" >> "$LEDGER"
echo "[up $(date +%T)] готово. НЕ ЗАБУДЬ down.sh — сторожок снесёт кластер старше 8 ч."
