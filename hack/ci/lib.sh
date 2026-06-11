#!/usr/bin/env bash
# 0.3c — общий слой CI-джобов (CI-агностичный: systemd-юниты лишь зовут скрипты).
# PATH-фикс обязателен: ~/.local/bin (kind/kubectl/gh) и go не в PATH non-login шеллов/юнитов.
export PATH="$HOME/.local/bin:/usr/local/go/bin:$PATH"

NEON_CI_STATE="${NEON_CI_STATE:-$HOME/.local/state/neon-ci}"
mkdir -p "$NEON_CI_STATE"

# ci_status <job> <ok|fail|noop|...> [msg] — основной статус джоба. Строка несёт привязку к коммиту
# репо (ревью 0.3c F7: «gate ok» без атрибуции бесполезен как evidence) и грязность дерева.
ci_status() {
  local rev dirty
  rev="$(git -C "${REPO:-$HOME/neon-operator}" rev-parse --short HEAD 2>/dev/null || echo '?')"
  dirty="$( [ -n "$(git -C "${REPO:-$HOME/neon-operator}" status --porcelain 2>/dev/null)" ] && echo dirty || echo clean )"
  printf '%s %s rev=%s(%s) %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$2" "$rev" "$dirty" "${3:-}" \
    > "$NEON_CI_STATE/$1.status"
}

# ci_skip <job> <msg> — skip пишется в ОТДЕЛЬНЫЙ файл: затирание ok/fail скипами скрывало
# деградацию неделями (ревью F1).
ci_skip() {
  printf '%s skip %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "${2:-}" > "$NEON_CI_STATE/$1.last-skip"
}

# ci_job <job> — арм канала на немоделированные падения: под set -e любой неучтённый сбой обязан
# оставить fail-статус, иначе канал лжёт вчерашним ok (ревью F2). Зови сразу после source lib.sh.
ci_job() {
  CI_JOB_NAME="$1"
  CI_JOB_DONE=0
  trap 'rc=$?; if [ "$CI_JOB_DONE" != "1" ] && [ $rc -ne 0 ]; then ci_status "$CI_JOB_NAME" fail "unexpected exit rc=$rc line=$LINENO"; fi' EXIT
}
ci_done() { CI_JOB_DONE=1; }

# with_lock <lockfile> <job-label> — flock с ДИНАМИЧЕСКИМ fd (жёсткий fd 9 в одном процессе с двумя
# замками молча ронял первый — ревью F10). CI-режим: занято ⇒ честный skip; интерактив — ждать.
with_lock() {
  local lockfile="$1" label="$2" lockfd
  exec {lockfd}>"$lockfile"
  if [ "${NEON_CI_WAIT:-0}" = "1" ]; then
    flock -w 1800 "$lockfd" || { echo "ERROR: lock $lockfile занят >30м" >&2; exit 1; }
  else
    if ! flock -n "$lockfd"; then
      echo "SKIP: $label — lock $lockfile занят (конкурентный прогон)"
      ci_skip "$label" "lock busy"
      ci_done; exit 0
    fi
  fi
}

# require_disk <GB> <job> — дисковая прекондиция (ревью F9: диск-фулл на этом хосте бьёт и kind/etcd,
# и registry-том — канонические артефакты пина).
require_disk() {
  local need="$1" job="$2" free
  free="$(df -BG --output=avail / | tail -1 | tr -dc 0-9)"
  if [ "$free" -lt "$need" ]; then
    echo "ERROR: свободно ${free}G < ${need}G — отказ (диск-фулл корёжит kind/etcd/registry)" >&2
    ci_status "$job" fail "disk low: ${free}G"
    ci_done; exit 1
  fi
}
