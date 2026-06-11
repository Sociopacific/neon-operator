#!/usr/bin/env bash
# 0.3c — nightly-страж синхронизации пина: «истина в трёх местах» обязана совпадать.
#   (а) digest'ы: registry ↔ таблица docs/upstream-pin.md ↔ константы test/e2e/e2e_suite_test.go;
#   (б) gitlink'и PG-субмодулей: worktree пина ↔ таблица docs/upstream-pin.md (по-строчно, не substring);
#   (в) preflight pullability; (г) свежесть гейта (мета-надзор: молчаливое отмирание nightly-гейта).
# ЯКОРЬ — сам док: пин и TAG парсятся из заголовка upstream-pin.md (хардкод был бы четвёртой копией
# истины — ревью F5); HEAD worktree ассертится против пина. Все дрейфы собираются, не первый.
# Registry-ошибки: ретрай с бэкоффом (reboot: docker ещё не поднят — ревью F4), затем fail-closed.
set -euo pipefail
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
ci_job pin-sync

REPO="${REPO:-/home/sociopacific/neon-operator}"
DOC="${DOC:-$REPO/docs/upstream-pin.md}"
E2E="${E2E:-$REPO/test/e2e/e2e_suite_test.go}"
NEON_SRC="${NEON_SRC:-/home/sociopacific/neon-pin}"
REGISTRY="${REGISTRY:-localhost:5000}"
GATE_MAX_AGE_DAYS="${GATE_MAX_AGE_DAYS:-7}"

PIN="$(grep -m1 -oE 'Текущий пин:\*\* `[a-f0-9]{40}`' "$DOC" | grep -oE '[a-f0-9]{40}')"
[ -n "$PIN" ] || { echo "ERROR: пин не распарсен из $DOC" >&2; ci_status pin-sync fail "doc unparsable"; ci_done; exit 1; }
# Тег образов читается ИЗ дока (не выводится из пина): субмодульный бамп даёт тег `<sha>-pgNN.M`
# при неизменном монорепо-коммите — деривация ${PIN:0:7} проверяла бы устаревшие образы (ревью 0.7b F1).
DOC_TAG="$(grep -m1 -oE 'Тег образов own-build:\*\* `[^`]+`' "$DOC" | grep -oE '`[^`]+`' | tr -d '`')"
TAG="${TAG:-${DOC_TAG:-${PIN:0:7}}}"

fail=0
err() { echo "DRIFT: $*" >&2; fail=1; }

# --- якорь worktree: HEAD == пин (0.5 будет крутить чекауты вокруг базового клона — ревью F5b)
HEAD_SHA="$(git -C "$NEON_SRC" rev-parse HEAD)"
[ "$HEAD_SHA" = "$PIN" ] || err "worktree HEAD=$HEAD_SHA ≠ пин=$PIN (gitlink-сверка была бы по чужому коммиту)"

registry_digest() { # repo → digest | ABSENT; ретрай 6×20с на сетевых ошибках, затем fail-closed
  local code hdrs attempt
  hdrs="$(mktemp)"
  for attempt in 1 2 3 4 5 6; do
    code="$(curl -s -o /dev/null -D "$hdrs" -w '%{http_code}' \
      -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
      "http://${REGISTRY}/v2/$1/manifests/$TAG" 2>/dev/null)" || code=000
    [ "$code" = "000" ] || break
    sleep 20
  done
  case "$code" in
    200) awk -F': ' 'tolower($1)=="docker-content-digest"{print $2}' "$hdrs" | tr -d '\r'; rm -f "$hdrs" ;;
    404) rm -f "$hdrs"; echo "ABSENT" ;;
    *) rm -f "$hdrs"; echo "ERROR: registry ответил '$code' на $1:$TAG — fail-closed" >&2; ci_status pin-sync fail "registry $code"; ci_done; exit 1 ;;
  esac
}

doc_digest() { # repo → digest из таблицы дока
  awk -F'|' -v repo="$1" '$2 ~ "`"repo"`" {gsub(/[ `]/,"",$4); print $4; exit}' "$DOC"
}

echo "== пин $PIN (tag $TAG): digest'ы registry ↔ док ↔ e2e =="
for repo in build-tools neon-storage neon-compute-node-v14 neon-compute-node-v15 neon-compute-node-v16 neon-compute-node-v17; do
  reg="$(registry_digest "$repo")"
  doc="$(doc_digest "$repo")"
  [ -n "$doc" ] || { err "$repo: нет строки в таблице дока"; continue; }
  [ "$reg" = "$doc" ] || err "$repo: registry=$reg ≠ док=$doc"
done

e2e_storage="$(grep -oE 'defaultNeonDigest\s*=\s*"[^"]+"' "$E2E" | grep -oE 'sha256:[a-f0-9]+' || true)"
[ "$e2e_storage" = "$(doc_digest neon-storage)" ] || err "e2e defaultNeonDigest=${e2e_storage:-НЕ НАЙДЕН} ≠ док"
for v in 14 15 16 17; do
  e2e_d="$(grep -oE "${v}:\s*\"sha256:[a-f0-9]+\"" "$E2E" | grep -oE 'sha256:[a-f0-9]+' || true)"
  [ "$e2e_d" = "$(doc_digest "neon-compute-node-v${v}")" ] || err "e2e computeDigests[$v]=${e2e_d:-НЕ НАЙДЕН} ≠ док"
done

echo "== gitlink'и субмодулей: worktree ↔ док (по-строчно) =="
rows=0
while read -r _ _ sha path; do
  rows=$((rows+1))
  # формат дока: | `vendor/postgres-vNN` | `sha` | — бэктики срезаем до матча
  doc_sha="$(awk -v p="$path" 'index($0, p) {gsub(/`/,""); for(i=1;i<=NF;i++) if ($i ~ /^[a-f0-9]{40}$/) {print $i; exit}}' "$DOC")"
  [ "$sha" = "$doc_sha" ] || err "gitlink $path: worktree=$sha ≠ док=${doc_sha:-НЕ НАЙДЕН}"
done < <(git -C "$NEON_SRC" ls-tree HEAD -- 'vendor/postgres-v14' 'vendor/postgres-v15' 'vendor/postgres-v16' 'vendor/postgres-v17')
[ "$rows" -eq 4 ] || err "gitlink-проверка увидела $rows строк вместо 4 — vacuous pass запрещён"

echo "== preflight pullability =="
docker pull -q "$REGISTRY/neon-storage:$TAG" >/dev/null || err "docker pull $REGISTRY/neon-storage:$TAG не прошёл"

echo "== свежесть гейта (мета-надзор) =="
gate_file="$NEON_CI_STATE/gate.status"
if [ -f "$gate_file" ]; then
  age_days=$(( ( $(date +%s) - $(date -d "$(awk '{print $1}' "$gate_file")" +%s) ) / 86400 ))
  [ "$age_days" -le "$GATE_MAX_AGE_DAYS" ] || err "гейт не давал ok/fail $age_days дн. (соук держит стенд? wedged lock?) — см. gate.last-skip"
else
  echo "  (gate.status ещё не существует — первый прогон, не дрейф)"
fi

if [ "$fail" = "0" ]; then
  echo "OK: пин синхронен (registry/док/e2e/gitlink'и/гейт-свежесть)"; ci_status pin-sync ok; ci_done; exit 0
else
  ci_status pin-sync fail "drift detected"; ci_done; exit 1
fi
