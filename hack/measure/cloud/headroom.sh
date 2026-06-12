#!/usr/bin/env bash
# 1.7/D.18 п.4 — headroom-примитив БЕЗ нашего контроллера (он D.7/Ф6): in-place resize (GA 1.35):
# под просит resize сверх свободного → PodResizePending/Deferred; удаляем balloon → время до
# применения resize + время реакции scheduler'а. Поллинг 100 мс, поэтому числа = верхняя грань ±0.1с.
set -euo pipefail
cd "$(dirname "$0")"; source ./env.sh
NS=headroom; NODE_SEL=${NODE_SEL:-}
IMG=${DUMMY_IMAGE}

kubectl create ns $NS --dry-run=client -o yaml | kubectl apply -f -
trap 'kubectl delete ns '$NS' --wait=false 2>/dev/null || true' EXIT

node=$(kubectl get nodes -o jsonpath='{.items[0].metadata.name}')
alloc=$(kubectl get node "$node" -o jsonpath='{.status.allocatable.cpu}')
case "$alloc" in *m) am=${alloc%m};; *) am=$((alloc*1000));; esac
# balloon 70% + target 50% > 100% allocatable ⇒ Deferred гарантирован; после delete balloon target влезает
BALLOON_CPU=${BALLOON_CPU:-$((am*70/100))m}
TARGET_CPU=${TARGET_CPU:-$((am*50/100))m}
WAITER_CPU=${WAITER_CPU:-$((am*45/100))m}
echo "[headroom] нода $node, allocatable=$alloc → balloon=$BALLOON_CPU target=$TARGET_CPU"

# victim: маленький, потом попросит много; balloon: съедает почти всё свободное на той же ноде
kubectl -n $NS apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata: {name: victim}
spec:
  nodeName: $node
  terminationGracePeriodSeconds: 0
  containers:
    - name: c
      image: $IMG
      command: ["sleep","86400"]
      resizePolicy: [{resourceName: cpu, restartPolicy: NotRequired}]
      resources: {requests: {cpu: 100m, memory: 64Mi}}
---
apiVersion: v1
kind: Pod
metadata: {name: balloon}
spec:
  nodeName: $node
  terminationGracePeriodSeconds: 0
  containers:
    - name: c
      image: $IMG
      command: ["sleep","86400"]
      resources: {requests: {cpu: $BALLOON_CPU, memory: 64Mi}}
EOF
kubectl -n $NS wait --for=condition=Ready pod/victim pod/balloon --timeout=120s

# resize сверх свободного → ждём Deferred/Pending
kubectl -n $NS patch pod victim --subresource resize --type strategic \
  -p "{\"spec\":{\"containers\":[{\"name\":\"c\",\"resources\":{\"requests\":{\"cpu\":\"$TARGET_CPU\"}}}]}}"
for i in $(seq 1 50); do
  cond=$(kubectl -n $NS get pod victim -o jsonpath='{.status.conditions[?(@.type=="PodResizePending")].reason}' 2>/dev/null || true)
  [ -n "$cond" ] && break; sleep 0.1
done
echo "[headroom] resize pending: reason=${cond:-НЕ-НАСТУПИЛ(возможно влез)}"

# освобождение: t0=delete balloon → t1=resize применён (allocated в статусе)
t0=$(date +%s.%N)
kubectl -n $NS delete pod balloon --wait=false >/dev/null
tm=${TARGET_CPU%m}
for i in $(seq 1 600); do
  cur=$(kubectl -n $NS get pod victim -o jsonpath='{.status.containerStatuses[0].resources.requests.cpu}' 2>/dev/null || true)
  case "$cur" in *m) cm=${cur%m};; "") cm=0;; *) cm=$((cur*1000));; esac
  [ "$cm" -ge "$tm" ] && break; sleep 0.1
done
t1=$(date +%s.%N)
echo "[headroom] balloon-delete → resize применён: $(echo "$t1 $t0" | awk '{printf "%.2fs", $1-$2}') (cur=$cur)"

# реакция scheduler'а на освобождение: pending-под садится после delete balloon-2
kubectl -n $NS delete pod victim --wait=true >/dev/null   # фаза 2 без victim: balloon2 70% + waiter 45%
kubectl -n $NS apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata: {name: balloon2}
spec:
  nodeName: $node
  terminationGracePeriodSeconds: 0
  containers: [{name: c, image: $IMG, command: ["sleep","86400"], resources: {requests: {cpu: $BALLOON_CPU}}}]
EOF
kubectl -n $NS wait --for=condition=Ready pod/balloon2 --timeout=120s
kubectl -n $NS apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata: {name: waiter}
spec:
  nodeSelector: {kubernetes.io/hostname: $node}
  terminationGracePeriodSeconds: 0
  containers: [{name: c, image: $IMG, command: ["sleep","86400"], resources: {requests: {cpu: $WAITER_CPU}}}]
EOF
sleep 2
t0=$(date +%s.%N)
kubectl -n $NS delete pod balloon2 --wait=false >/dev/null
kubectl -n $NS wait --for=jsonpath='{.status.phase}'=Running pod/waiter --timeout=180s >/dev/null
t1=$(date +%s.%N)
echo "[headroom] balloon-delete → pending-под Running: $(echo "$t1 $t0" | awk '{printf "%.2fs", $1-$2}')"
