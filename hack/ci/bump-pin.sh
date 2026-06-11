#!/usr/bin/env bash
# 0.7b — оркестратор процедуры бампа пина (RFC v1.16 E.7). Связывает уже протестированные по
# отдельности под-джобы (build.sh, bundle.sh, run-contract.sh, make test-e2e-stand, check-pin-sync.sh)
# в последовательность E.7(0–4) + digest-resync, СТОПится на ручном шаге E.7(2).
#
# Режимы:
#   --dry-run                 — печать плана + валидация под-инструментов, БЕЗ сборки/мутаций
#   --type monorepo|submodule — тип бампа (E.7 а/б)
#   --candidate <sha|pg-head> — кандидатский коммит монорепо или голова REL_*_STABLE_neon
#   --tag <tag>               — тег образов кандидата (default: см. TAG-схему ниже)
#   --use-current-pin         — gate-plumbing: прогнать contract+gate против ТЕКУЩЕГО пина (стенд-ин
#                               кандидата; доказывает оркестрацию без многочасового build)
#
# ЧЕСТНО: полный build-кандидата end-to-end не прогонялся — реального кандидат-пина нет (апстрим
# заморожен с 31.07.2025). Каждый под-шаг протестирован в 0.3b/0.3c/0.4b-iii/0.7a; оркестрация —
# dry-run + --use-current-pin. Первый реальный бамп пройдёт полный путь.
set -euo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

REPO="${REPO:-/home/sociopacific/neon-operator}"
NEON_SRC="${NEON_SRC:-/home/sociopacific/neon-pin}"
NEON_BASE="${NEON_BASE:-/home/sociopacific/neon}"
DOC="$REPO/docs/upstream-pin.md"

DRY_RUN=0; TYPE=""; CANDIDATE=""; TAG=""; USE_CURRENT=0
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY_RUN=1 ;;
    --type) TYPE="$2"; shift ;;
    --candidate) CANDIDATE="$2"; shift ;;
    --tag) TAG="$2"; shift ;;
    --use-current-pin) USE_CURRENT=1 ;;
    *) echo "неизвестный аргумент: $1" >&2; exit 2 ;;
  esac
  shift
done

step() { echo; echo "== E.7 шаг: $* =="; }
note() { echo "  $*"; }

# --- под-инструменты на месте (валидируется всегда) ---
for tool in "$REPO/hack/neon-build/build.sh" "$REPO/hack/neon-build/bundle.sh" \
            "$REPO/hack/ci/run-contract.sh" "$REPO/hack/ci/check-pin-sync.sh"; do
  [ -x "$tool" ] || { echo "ERROR: под-инструмент отсутствует/не исполняем: $tool" >&2; exit 1; }
  bash -n "$tool" || { echo "ERROR: синтаксис $tool" >&2; exit 1; }
done
note "под-инструменты E.7 на месте и синтаксически валидны"

# --- gate-plumbing стенд-ин: оркестрация contract+gate против текущего пина ---
if [ "$USE_CURRENT" = "1" ]; then
  ci_job bump
  step "gate-plumbing (--use-current-pin): contract + stand-gate против текущего пина"
  note "это НЕ бамп — доказательство, что оркестрация реально зовёт и проверяет под-джобы"
  "$REPO/hack/ci/run-contract.sh" || { ci_status bump fail "contract"; ci_done; exit 1; }
  "$REPO/hack/ci/run-gate.sh"      || { ci_status bump fail "gate"; ci_done; exit 1; }
  # run-gate.sh выходит 0 и на ЛЕГИТИМНОМ skip (стенд занят / WIP не форматирован) — для бампа это НЕ
  # «гейт прошёл». Проверяем, что гейт реально дал ok, а не skip (ревью 0.7b non-finding caveat).
  gate_state="$(awk '{print $2}' "$NEON_CI_STATE/gate.status" 2>/dev/null || echo missing)"
  [ "$gate_state" = "ok" ] || { echo "ERROR: gate не дал ok (state=$gate_state — skip/занят?); плумбинг недоказан"; ci_status bump fail "gate not ok: $gate_state"; ci_done; exit 1; }
  "$REPO/hack/ci/check-pin-sync.sh" || { ci_status bump fail "pin-sync"; ci_done; exit 1; }
  ci_status bump ok "plumbing green"; ci_done
  echo; echo "OK: оркестрация contract+gate+pin-sync прогналась реально (стенд-ин текущего пина)"
  exit 0
fi

# --- бамп требует типа и кандидата ---
[ -n "$TYPE" ] || { echo "ERROR: --type monorepo|submodule обязателен (или --use-current-pin)" >&2; exit 2; }
[ -n "$CANDIDATE" ] || { echo "ERROR: --candidate обязателен" >&2; exit 2; }

# TAG-схема (research вопрос 7): монорепо — 7-символьный short-sha; субмодульный — <7sha>-pgNN.M.
# Ровно 7 символов (НЕ git rev-parse --short, который тут даёт 9) — иначе рассинхрон с тегом дока и
# check-pin-sync (ревью 0.7b F1). Этот тег обязан быть записан в upstream-pin.md «Тег образов own-build».
if [ -z "$TAG" ]; then
  case "$TYPE" in
    monorepo) TAG="${CANDIDATE:0:7}" ;;
    submodule) TAG="$(git -C "$NEON_SRC" rev-parse HEAD | cut -c1-7)-$CANDIDATE" ;;
  esac
fi

step "0. префлайт"
note "L2-замок /var/lock/neon-pin.lock: ASSERT-AND-RELEASE, НЕ удерживать (ревью 0.7b F2):"
note "  build.sh/bundle.sh берут тот же замок EXCLUSIVE сами — удержание оркестратором = self-deadlock"
if [ "$DRY_RUN" = "0" ]; then
  exec {pinlock}>/var/lock/neon-pin.lock
  flock -w 60 "$pinlock" || { echo "ERROR: pin-lock занят (build/bundle бежит?)"; exit 1; }
  flock -u "$pinlock"   # сразу отпускаем — под-инструменты возьмут свой
fi
note "clean-assert обоих worktree (грязь = непроверяемый источник / эталон диффа E.7)"
for wt in "$NEON_SRC" "$NEON_BASE"; do
  dirt="$(git -C "$wt" status --porcelain --ignore-submodules=none 2>/dev/null || echo UNREADABLE)"
  if [ -n "$dirt" ]; then
    if [ "$DRY_RUN" = "1" ]; then
      note "WARNING (dry-run): $wt грязный — реальный бамп здесь откажет:"; echo "$dirt" | head -3 | sed 's/^/    /'
    else
      echo "ERROR: worktree $wt грязный:"; echo "$dirt" | head -5; exit 1
    fi
  fi
done
note "сеть до github (fetch кандидата) — обязательна на реальном бампе"

step "1. чекаут кандидата ($TYPE)"
case "$TYPE" in
  monorepo)
    note "git -C $NEON_BASE worktree remove --force ../neon-cand 2>/dev/null; git -C $NEON_BASE worktree prune  # F3: повторный бамп иначе упрётся в 'already exists'"
    note "git -C $NEON_BASE fetch origin $CANDIDATE  # blob:none дофетчит при checkout"
    note "git -C $NEON_BASE worktree add ../neon-cand $CANDIDATE && submodule update --init --recursive"
    note "CAND_SRC=../neon-cand  (его чистоту ассертит сам build.sh; clean-assert выше — pin+base)" ;;
  submodule)
    note "монорепо-коммит НЕ меняется; для каждого vendor/postgres-vNN:"
    note "  git fetch origin REL_NN_STABLE_neon && checkout голову ($CANDIDATE)"
    note "re-roll compute/patches/* против нового PG-минора — ОБЯЗАТЕЛЕН (E.7); Hunk FAILED ⇒ стоп"
    note "CAND_SRC=$NEON_SRC (тот же worktree, поднятые субмодули)" ;;
  *) echo "ERROR: --type должен быть monorepo|submodule" >&2; exit 2 ;;
esac

step "2. build кандидата → digest'ы (E.7 шаг 0)"
note "NEON_SRC=<cand> NEON_PIN=$CANDIDATE TAG=$TAG REPUSH=0 build.sh"
note "build.sh сам: repush-guard (новый тег — пройдёт), runtime-провенанс, rotten-patch RED"
note "  ↳ провал docker build на compute/patches ⇒ 'вероятен re-roll compute/patches (E.7)'"
note "bundle.sh для кандидата (оффлайн-артефакт)"

step "3. contract-drift CI на КАНДИДАТСКИХ образах (E.7 шаг 1)"
note "E2E_NEON_IMAGE=localhost:5000/neon-storage:$TAG E2E_COMPUTE_IMAGE_V17=...:$TAG run-contract.sh"
note "(сейчас в сьюте E.1; E.2–E.6 дорастают по фазам — бамп гоняет СУЩЕСТВУЮЩИЕ)"

# ПОРЯДОК: RFC E.7 — 0→1→2(ручной дифф)→3(kind+e2e)→4. Здесь ручной шаг 2 печатается ПЕРЕД дорогими
# kind/e2e СОЗНАТЕЛЬНО (ревью 0.7b F4): слом контракта на дифф-обзоре отклоняет кандидата до того, как
# тратить часы на ресет стенда + e2e. Исполнять в этом порядке (2 перед 3), не в порядке печати RFC.
step "2. РУЧНОЙ шаг E.7(2) — дифф-обзор (CI НЕ автоматизирует; ПЕРЕД дорогими kind/e2e)"
note "дифф proxy/ compute_tools/ storage_controller/ + pgxn/neon/ (D.2) + libs/compute_api/ (E.3)"
note "между текущим пином и кандидатом; человек+агенты; слом контракта ⇒ правка RFC (новая версия) ⇒ СТОП"

step "3. kind-матрица + стенд-гейт на кандидате (E.7 шаг 3)"
note "down.sh && up.sh  # era-маркер: смена образов ⇒ fail-fast, ресет стенда — штатный шаг"
note "make test-e2e-stand E2E_NEON_IMAGE=...:$TAG E2E_COMPUTE_IMAGE=...-v%d:$TAG E2E_*_DIGEST=<new>"

step "4. digest-resync + бамп (E.7 шаг 4) — PR, НЕ автоправка"
note "новые digest'ы (из вывода build.sh) обновить в ДВУХ местах + тег:"
note "  1) $DOC — таблица digest'ов образов + поле «Тег образов own-build» (= $TAG) + gitlink'и (submodule)"
note "  2) test/e2e/e2e_suite_test.go — defaultNeonDigest / defaultComputeDigests"
note "затем: TAG=$TAG hack/ci/check-pin-sync.sh ⇒ зелёный (3-сторонняя сверка) — гейт бампа"
note "  (check-pin-sync читает тег из дока — субмодульный <sha>-pgNN.M проверится против НУЖНЫХ образов)"
note "коммит = PR бампа; релизы оператора ссылаются только на прошедший процедуру пин"

if [ "$DRY_RUN" = "1" ]; then
  echo; echo "DRY-RUN: план напечатан, под-инструменты валидны, ничего не собрано/изменено."
  exit 0
fi
echo; echo "ERROR: реальный бамп требует ручного исполнения шагов выше (нет кандидат-пина для автопрогона)." >&2
echo "Запусти под-инструменты по плану; полный автопрогон появится при первом настоящем бампе." >&2
exit 3
