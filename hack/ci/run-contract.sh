#!/usr/bin/env bash
# 0.7a — контракт-джоб (RFC E.1): немодифицированный own-build прокси против in-process стаба.
# НЕ требует стенда (docker + registry-образы), поэтому без L1; но трогает docker — короткий L-замок
# на pin-lock НЕ нужен (build.sh не бежит параллельно по дизайну, а образы только читаются).
# Гоняется на образах ИЗ registry (пересборка пина небитово-воспроизводима — research drift-нюанс 1).
set -euo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
ci_job contract
REPO="${REPO:-/home/sociopacific/neon-operator}"
cd "$REPO"

require_disk 20 contract
if make test-contract; then
  ci_status contract ok; ci_done; echo "OK: contract green"
else
  ci_status contract fail "make test-contract failed"; ci_done; exit 1
fi
