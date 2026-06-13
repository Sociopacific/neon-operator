#!/usr/bin/env bash
# 1.7/S3 — бюджеты wake-критичных API-вызовов под фоновым churn. apibudget patch (патч готового пода
# = claim-путь) + create netpol + watch-латентность, на фоне 0/25/50 под-с создания. Это слагаемые
# identity-шага wake p99 (§4.5 rfc:396, §4.3в rfc:367). usage: ./s3-apibudget.sh
set -euo pipefail
cd "$(dirname "$0")"; source ./env.sh
export KUBECONFIG=$HOME/.kube/cloudweek
OUT="$(pwd)/out/s3"; mkdir -p "$OUT"
BIN=./apibudget/apibudget
sum=$OUT/summary.txt; : > "$sum"

echo "[s3 $(date +%T)] setup целевых подов (claim-мишени)"
$BIN -kubeconfig $KUBECONFIG -mode setup -targets 20 -image busybox >/dev/null 2>&1 || true
kubectl -n apibudget wait --for=condition=Ready pod --all --timeout=120s >/dev/null 2>&1 || true

run_level() {
  local label=$1 bg=$2   # bg: none | heavy
  local bgpid=""
  if [ "$bg" = heavy ]; then
    echo "[s3:$label $(date +%T)] фон: непрерывный churn (пул 500, delete+recreate, qps 50)"
    ( cd kb && STEADY=500 QPS=50 PERCENT=100 DELAY=0s CYCLES=60 DUMMY_IMAGE=busybox \
        kube-burner init -c churn.yml --uuid "s3-bg-$label" >/dev/null 2>&1 ) &
    bgpid=$!
    sleep 20   # дать фону выйти на режим (создать пул и начать churn)
  fi
  echo "[s3:$label $(date +%T)] apibudget под фоном=$bg" | tee -a "$sum"
  $BIN -kubeconfig $KUBECONFIG -mode patch  -n 300 -out "$OUT/$label.csv" 2>&1 | tee -a "$sum"
  $BIN -kubeconfig $KUBECONFIG -mode netpol -n 60  -out "$OUT/$label.csv" 2>&1 | tee -a "$sum"
  if [ -n "$bgpid" ]; then kill "$bgpid" 2>/dev/null || true; pkill -P "$bgpid" 2>/dev/null || true; kubectl delete ns churn --wait=true --timeout=150s 2>/dev/null || true; fi
  echo "---" | tee -a "$sum"
}

run_level baseline none
run_level under-churn heavy

echo "[s3 $(date +%T)] готово"; cat "$sum" | grep -E "под фоном|_api|netpol_create|watch_"
