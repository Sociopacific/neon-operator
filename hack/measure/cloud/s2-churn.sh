#!/usr/bin/env bash
# 1.7/S2 — один уровень churn-рампы. Гоняю с растущей агрессивностью (DELAY↓), снимаю podLatency
# (kube-burner) + достигнутый темп + сигналы деградации (FailedScheduling/Throttling events,
# apiserver inflight через GKE control-plane metrics, если скрейпится). Драйвлю уровни вручную,
# наблюдая (никакого холостого ожидания). usage: LABEL=l1 STEADY=600 QPS=20 PERCENT=20 DELAY=10s CYCLES=12 ./s2-churn.sh
set -euo pipefail
cd "$(dirname "$0")"; source ./env.sh
export KUBECONFIG=$HOME/.kube/cloudweek
LABEL=${LABEL:?LABEL}; STEADY=${STEADY:-600}; QPS=${QPS:-20}; PERCENT=${PERCENT:-20}; DELAY=${DELAY:-10s}; CYCLES=${CYCLES:-12}
export STEADY QPS PERCENT DELAY CYCLES DUMMY_IMAGE=${DUMMY_IMAGE:-busybox}
OUT="$(pwd)/out/s2"; mkdir -p "$OUT"
log=$OUT/$LABEL.log; csv=$OUT/envelope.csv
[ -f "$csv" ] || echo "label,steady,qps,percent,delay,cycles,wall_s,churned_pods,achieved_rate_pps,podscheduled_p99_ms,ready_p99_ms,containersready_p99_ms,failedsched_events,throttle_events" > "$csv"

echo "[s2:$LABEL $(date +%T)] STEADY=$STEADY QPS=$QPS PERCENT=$PERCENT DELAY=$DELAY CYCLES=$CYCLES"
t0=$(date +%s)
# kube-burner резолвит objectTemplate относительно CWD → запускаем из kb/
( cd kb && kube-burner init -c churn.yml --uuid "s2-$LABEL" ) 2>&1 | tee "$log" | grep -E "took|99th|Throttling|error" || true
t1=$(date +%s); wall=$((t1-t0))

# достигнутый темп: churn = CYCLES циклов × PERCENT% × STEADY пересозданий, делённое на wall
churned=$(python3 -c "print(int($CYCLES*$PERCENT/100*$STEADY))")
rate=$(python3 -c "print(f'{$churned/max($wall,1):.1f}')")
p99of() { grep "$1 99th" "$log" | grep -v ContainersReady | tail -1 | sed -E 's/.*99th: ([0-9]+).*/\1/'; }
ps99=$(grep "PodScheduled 99th" "$log" | tail -1 | sed -E 's/.*99th: ([0-9]+).*/\1/'); ps99=${ps99:-NA}
rd99=$(p99of "Ready"); rd99=${rd99:-NA}
cr99=$(grep "ContainersReady 99th" "$log" | tail -1 | sed -E 's/.*99th: ([0-9]+).*/\1/'); cr99=${cr99:-NA}
fs=$(kubectl get events -A --field-selector reason=FailedScheduling 2>/dev/null | grep -c churn || true); fs=${fs:-0}
thr=$(grep -ci "throttl" "$log" || true); thr=${thr:-0}

echo "$LABEL,$STEADY,$QPS,$PERCENT,$DELAY,$CYCLES,$wall,$churned,$rate,$ps99,$rd99,$cr99,$fs,$thr" >> "$csv"
echo "[s2:$LABEL $(date +%T)] wall=${wall}s achieved≈${rate} pod/s | PodScheduled p99=${ps99}ms Ready p99=${rd99}ms | FailedSched=$fs throttle=$thr"
# подчистить namespace churn между уровнями (ждём удаления — иначе следующий уровень упрётся в Terminating)
kubectl delete ns churn --wait=true --timeout=150s 2>/dev/null || true
