#!/usr/bin/env bash
# 0.7a — контракт-джоб (RFC E.1): немодифицированный own-build прокси против in-process стаба.
# НЕ требует стенда (docker + registry-образы), поэтому без L1. Гоняется на образах ИЗ registry
# (пересборка пина небитово-воспроизводима — research drift-нюанс 1).
# 0.7b-F3: SHARED-флок на pin-lock — несколько contract-прогонов сосуществуют, но НЕ во время
# exclusive build'а (build.sh переписывает теги под exclusive-флоком); закрывает гонку «contract
# читает образы посреди ребилда» (бамп-джоб 0.7b).
set -euo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
ci_job contract
REPO="${REPO:-/home/sociopacific/neon-operator}"
cd "$REPO"

exec {pinlock}>/var/lock/neon-pin.lock
flock -s -w "${LOCK_WAIT:-600}" "$pinlock" || { echo "ERROR: pin-lock занят exclusive (build бежит?)"; ci_status contract fail "pin-lock busy"; ci_done; exit 1; }

require_disk 20 contract
if make test-contract; then
  ci_status contract ok; ci_done; echo "OK: contract green"
else
  ci_status contract fail "make test-contract failed"; ci_done; exit 1
fi
