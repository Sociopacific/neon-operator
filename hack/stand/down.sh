#!/usr/bin/env bash
# P0.1 — tear down the local dev stand.
set -euo pipefail
CLUSTER="${CLUSTER:-neon-stand}"
kind delete cluster --name "$CLUSTER"
echo "Stand '$CLUSTER' deleted."
