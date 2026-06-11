#!/usr/bin/env bash
# 0.3c — weekly GC buildx-кэша к бюджету. НИКОГДА не прунить в ноль (холодная сборка = 2.5 ч).
# docker 29 переименовал --keep-storage → --reserved-space (проверено в 0.3c; research-флаг протух).
# Под L2 -n: прунить ПОД бегущей сборкой корректно, но превращает её тёплый кэш в холодный (ревью F9).
set -euo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
ci_job gc
BUDGET="${BUDGET:-400GB}"

with_lock /var/lock/neon-pin.lock gc

echo "== buildx du (до) =="; docker buildx du 2>/dev/null | tail -2
docker buildx prune --reserved-space="$BUDGET" -f >/dev/null
echo "== buildx du (после, бюджет $BUDGET) =="; docker buildx du 2>/dev/null | tail -2
ci_status gc ok "budget=$BUDGET"; ci_done
