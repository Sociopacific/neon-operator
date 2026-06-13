#!/usr/bin/env bash
# 1.7/S2 — один уровень свипа темпа создания. usage: LABEL=q20 QPS=20 ./s2-rate.sh
# Подаёт N=QPS×SECONDS созданий на устойчивом QPS, снимает PodScheduled/Ready p99 + 429/throttle.
set -euo pipefail
cd "$(dirname "$0")"; source ./env.sh
export KUBECONFIG=$HOME/.kube/cloudweek
LABEL=${LABEL:?LABEL}; QPS=${QPS:?QPS}; SECONDS_RUN=${SECONDS_RUN:-60}; NCAP=${NCAP:-1000}
N=$(( QPS * SECONDS_RUN )); [ "$N" -gt "$NCAP" ] && N=$NCAP   # стоячее число ≤ ёмкости узлов
export QPS N DUMMY_IMAGE=${DUMMY_IMAGE:-busybox}
OUT="$(pwd)/out/s2"; mkdir -p "$OUT"
log=$OUT/rate-$LABEL.log; csv=$OUT/rate-envelope.csv
[ -f "$csv" ] || echo "label,qps_target,n_pods,wall_s,achieved_rate_pps,podscheduled_p99_ms,podscheduled_avg_ms,ready_p99_ms,failedsched,throttle_client" > "$csv"

echo "[s2r:$LABEL $(date +%T)] target QPS=$QPS, N=$N подов (~${SECONDS_RUN}s подачи)"
t0=$(date +%s)
( cd kb && kube-burner init -c create-rate.yml --uuid "s2r-$LABEL" ) 2>&1 | tee "$log" \
  | grep -E "took|99th|hrottl|429|error|FailedScheduling" || true
t1=$(date +%s); wall=$((t1-t0))

rate=$(python3 -c "print(f'{$N/max($wall,1):.1f}')")
ps99=$(grep "PodScheduled 99th" "$log" | tail -1 | sed -E 's/.*99th: ([0-9]+).*/\1/'); ps99=${ps99:-NA}
psavg=$(grep "PodScheduled 99th" "$log" | tail -1 | sed -E 's/.*avg: ([0-9]+).*/\1/'); psavg=${psavg:-NA}
rd99=$(grep " Ready 99th" "$log" | grep -v ContainersReady | tail -1 | sed -E 's/.*99th: ([0-9]+).*/\1/'); rd99=${rd99:-NA}
fs=$(grep -c "FailedScheduling" "$log" || true); fs=${fs:-0}
thr=$(grep -ci "throttl" "$log" || true); thr=${thr:-0}

echo "$LABEL,$QPS,$N,$wall,$rate,$ps99,$psavg,$rd99,$fs,$thr" >> "$csv"
echo "[s2r:$LABEL $(date +%T)] wall=${wall}s achieved≈${rate}/s | PodScheduled p99=${ps99}ms avg=${psavg}ms Ready p99=${rd99}ms | FailedSched=$fs throttle=$thr"
kubectl delete ns churn --wait=true --timeout=150s 2>/dev/null || true
