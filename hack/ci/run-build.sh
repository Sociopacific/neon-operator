#!/usr/bin/env bash
# 0.3c — on-demand обёртка own-build раунда для systemd (`systemctl --user start neon-build`).
# REPUSH намеренно НЕ пробрасывается: перезапись тега — только ручной путь с чек-листом (0.3b).
# На текущем пине тег уже в registry ⇒ полная сборка с гарантированным отказом на push бессмысленна —
# быстрый noop (ревью F8); юнит осмыслен для нового пина (0.7, env через drop-in) или после потери
# registry-тома (тогда после пуша обязателен digest-resync чек-лист).
set -euo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
ci_job build
REPO="${REPO:-/home/sociopacific/neon-operator}"
REGISTRY="${REGISTRY:-localhost:5000}"
DOC="$REPO/docs/upstream-pin.md"

PIN="$(grep -m1 -oE 'Текущий пин:\*\* `[a-f0-9]{40}`' "$DOC" | grep -oE '[a-f0-9]{40}')"
TAG="${TAG:-${PIN:0:7}}"
code="$(curl -s -o /dev/null -w '%{http_code}' \
  -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.v2+json' \
  "http://${REGISTRY}/v2/neon-storage/manifests/$TAG" 2>/dev/null)" || code=000
if [ "$code" = "200" ]; then
  echo "NOOP: $TAG уже в registry — сборка осмысленна только для нового пина (0.7) или после потери тома"
  ci_status build noop "tag $TAG present"; ci_done; exit 0
fi

require_disk 100 build
if NEON_PIN="${NEON_PIN:-$PIN}" TAG="$TAG" REPUSH=0 "$REPO/hack/neon-build/build.sh"; then
  ci_status build ok; ci_done; echo "OK: build round green — не забудь digest-resync чек-лист, если это восстановление"
else
  rc=$?
  ci_status build fail "build.sh rc=$rc"; ci_done; exit "$rc"
fi
