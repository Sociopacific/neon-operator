#!/usr/bin/env bash
# P0.1 — tear down the local dev stand. (0.3c: под L1-замком — снос стенда под бегущим гейтом
# превращал бы регрессию в загадку.)
set -euo pipefail
export PATH="$HOME/.local/bin:$PATH"
CLUSTER="${CLUSTER:-neon-stand}"

exec {standlock}>/var/lock/neon-stand.lock
flock -w 600 "$standlock" || { echo "ERROR: /var/lock/neon-stand.lock занят (гейт бежит?)"; exit 1; }

kind delete cluster --name "$CLUSTER"
echo "Stand '$CLUSTER' deleted."
