#!/usr/bin/env bash
# 1.7/S5 — облачные точки D.13 (то, что kind принципиально не мог): replenish реального compute-образа
# (1.76ГБ) на настоящих нодах — ХОЛОДНЫЙ pull (нода без образа) vs ТЁПЛЫЙ (prepull≈0), по зонам;
# + кросс-AZ сетевой штраф (RTT same-zone vs cross-zone) — прокси цены кросс-AZ basebackup.
# Кросс-AZ basebackup и per-AZ pool-claim с реальным PS — требуют стенда (см. отчёт, не здесь).
set -euo pipefail
cd "$(dirname "$0")"; source ./env.sh
export KUBECONFIG=$HOME/.kube/cloudweek
IMG=$AR/neon-compute-node-v17:8f60b04
OUT="$(pwd)/out/s5"; mkdir -p "$OUT"; csv=$OUT/replenish.csv
echo "phase,zone,node,create_to_ready_s" > "$csv"
kubectl create ns s5 2>/dev/null || true

# узлы по зонам
declare -A ZNODE
while read -r n z; do ZNODE[$z]=$n; done < <(kubectl get nodes -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.metadata.labels.topology\.kubernetes\.io/zone}{"\n"}{end}')
echo "[s5] зоны/ноды: $(for z in "${!ZNODE[@]}"; do echo -n "$z=${ZNODE[$z]} "; done)"

start_pod_timed() { # $1=name $2=node $3=phase $4=zone — создать compute-под, замерить create→Ready
  local name=$1 node=$2 phase=$3 zone=$4
  kubectl -n s5 delete pod "$name" --wait=true --timeout=60s 2>/dev/null || true
  kubectl -n s5 apply -f - >/dev/null <<EOF
apiVersion: v1
kind: Pod
metadata: {name: $name, labels: {app: s5}}
spec:
  nodeName: $node
  terminationGracePeriodSeconds: 0
  containers:
    - name: c
      image: $IMG
      imagePullPolicy: IfNotPresent
      command: ["sleep","86400"]
      resources: {requests: {cpu: 50m, memory: 128Mi}}
EOF
  kubectl -n s5 wait --for=condition=Ready pod/$name --timeout=600s >/dev/null 2>&1 || true
  local created ready
  created=$(kubectl -n s5 get pod $name -o jsonpath='{.metadata.creationTimestamp}')
  ready=$(kubectl -n s5 get pod $name -o jsonpath='{.status.conditions[?(@.type=="Ready")].lastTransitionTime}')
  if [ -n "$created" ] && [ -n "$ready" ]; then
    local d=$(( $(date -d "$ready" +%s) - $(date -d "$created" +%s) ))
    echo "$phase,$zone,$node,$d" >> "$csv"
    echo "[s5:$phase $zone] create→Ready = ${d}s"
  else
    echo "$phase,$zone,$node,NA" >> "$csv"; echo "[s5:$phase $zone] NA (под не готов?)"
  fi
}

echo "=== ФАЗА COLD: ноды ещё без compute-образа (1.76ГБ pull с нуля) ==="
for z in "${!ZNODE[@]}"; do start_pod_timed "cold-$z" "${ZNODE[$z]}" cold "$z"; done

echo "=== prepull compute-образа на все ноды ==="
sed "s#\${DUMMY_IMAGE}#$IMG#g" kb/prepull.yml | kubectl apply -f - >/dev/null
kubectl -n prepull rollout status ds/prepull --timeout=600s 2>&1 | tail -1

echo "=== ФАЗА WARM: образ на ноде (pull≈0, replenish = scheduler+start) ==="
for z in "${!ZNODE[@]}"; do start_pod_timed "warm-$z" "${ZNODE[$z]}" warm "$z"; done

echo "=== КРОСС-AZ RTT (busybox ping, same-zone vs cross-zone) ==="
rttcsv=$OUT/crossaz-rtt.csv; echo "kind,from_zone,to_zone,rtt_avg_ms" > "$rttcsv"
zones=("${!ZNODE[@]}"); za=${zones[0]}; zb=${zones[1]}
# сервер-под в зоне za
kubectl -n s5 delete pod netsrv --wait=true --timeout=30s 2>/dev/null || true
kubectl -n s5 run netsrv --image=busybox --overrides="{\"spec\":{\"nodeName\":\"${ZNODE[$za]}\"}}" --command -- sleep 86400 >/dev/null
kubectl -n s5 wait --for=condition=Ready pod/netsrv --timeout=120s >/dev/null 2>&1 || true
srvip=$(kubectl -n s5 get pod netsrv -o jsonpath='{.status.podIP}')
ping_from() { # $1=zone $2=label
  local z=$1 lab=$2
  kubectl -n s5 delete pod "pinger-$lab" --wait=true --timeout=30s 2>/dev/null || true
  kubectl -n s5 run "pinger-$lab" --image=busybox --restart=Never --overrides="{\"spec\":{\"nodeName\":\"${ZNODE[$z]}\"}}" --command -- ping -c 20 -i 0.2 "$srvip" >/dev/null 2>&1 || true
  sleep 8; local out=$(kubectl -n s5 logs "pinger-$lab" 2>/dev/null | tail -2)
  local avg=$(echo "$out" | grep -oE "= [0-9.]+/[0-9.]+/" | grep -oE "/[0-9.]+/" | tr -d / )
  echo "$lab,$z,$za,${avg:-NA}" >> "$rttcsv"; echo "[s5:rtt $lab] $z→$za avg=${avg:-NA}ms"
}
ping_from "$za" same-zone
ping_from "$zb" cross-zone

echo "=== S5 DONE ==="; echo "--- replenish ---"; cat "$csv"; echo "--- cross-AZ RTT ---"; cat "$rttcsv"
