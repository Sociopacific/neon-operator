#!/usr/bin/env bash
# 0.3c — nightly/post-build гейт: lifecycle e2e на стенде. Замок L1 живёт в ИНСТРУМЕНТАХ
# (Makefile/up.sh/down.sh — ревью F3); здесь — только -n-предпроверка ради честного skip
# вместо часового ожидания под таймером.
set -euo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
ci_job gate
REPO="${REPO:-/home/sociopacific/neon-operator}"
cd "$REPO"

# предпроверка занятости (замок берёт и держит make — здесь только проба)
exec {probefd}>/var/lock/neon-stand.lock
if ! flock -n "$probefd"; then
  echo "SKIP: gate — стенд занят (соук/интерактив)"; ci_skip gate "stand busy"; ci_done; exit 0
fi
flock -u "$probefd"

require_disk 75 gate

# здоровье стенда (reboot-модель, ревью F4): emptyDir-инвариант up.sh означает, что после ребута
# хоста стенд жив, но с расщеплённым состоянием — это НЕ регрессия e2e, статус различим.
if ! hack/stand/check.sh >/dev/null 2>&1; then
  echo "STAND-DOWN: стенд нездоров (ребут? см. инвариант up.sh) — нужен down.sh && up.sh"
  ci_status gate stand-down "needs manual reset"; ci_done; exit 1
fi

# WIP-защита (ревью F7): make test-e2e транзитивно гоняет fmt/generate, которые ПЕРЕПИСЫВАЮТ
# трекаемые файлы — ночной гейт не имеет права молча редактировать незакоммиченный WIP разработчика.
unfmt="$(gofmt -l ./api ./cmd ./internal ./specs ./test ./utils 2>/dev/null || true)"
if [ -n "$unfmt" ]; then
  echo "SKIP: gate — WIP не отформатирован (gofmt тронул бы чужие файлы): $unfmt"
  ci_skip gate "wip unformatted"; ci_done; exit 0
fi

# снапшот грязи ДО/ПОСЛЕ (включая untracked — мусор самого гейта тоже грязь; LC_ALL=C для comm)
BEFORE="$(git status --porcelain | LC_ALL=C sort)"
if make test-e2e-stand; then
  AFTER="$(git status --porcelain | LC_ALL=C sort)"
  NEW_DIRT="$(LC_ALL=C comm -13 <(echo "$BEFORE") <(echo "$AFTER") || true)"
  if [ -n "$NEW_DIRT" ]; then
    echo "ERROR: гейт ДОБАВИЛ грязь в дерево:" >&2; echo "$NEW_DIRT" >&2
    ci_status gate fail "gate added dirt"; ci_done; exit 1
  fi
  ci_status gate ok; ci_done; echo "OK: gate green"
else
  ci_status gate fail "e2e failed"; ci_done; exit 1
fi
