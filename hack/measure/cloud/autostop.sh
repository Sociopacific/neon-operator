#!/usr/bin/env bash
# 1.7 — бэкстоп жёсткого лимита жизни (переживает ребут homelab, в отличие от detached-таймера up.sh).
# Сносит любой кластер, который (а) прошёл свой дедлайн (out/<cluster>.deadline), либо (б) вообще без
# дедлайн-файла (сирота после упавшего up.sh). usage: autostop.sh [check] | autostop.sh install (cron 15м)
set -euo pipefail
cd "$(dirname "$0")"; source ./env.sh
LOG=out/autostop.log; mkdir -p out

if [ "${1:-check}" = install ]; then
  line="*/15 * * * * /usr/bin/env bash $(pwd)/autostop.sh check >> $(pwd)/$LOG 2>&1"
  { crontab -l 2>/dev/null | grep -v "cloud/autostop.sh\|cloud/watchdog.sh" || true; echo "$line"; } | crontab -
  echo "cron установлен (каждые 15 мин): $line"; exit 0
fi

now=$(date +%s); found=0
while IFS= read -r name; do
  [ -z "$name" ] && continue; found=1
  df="out/$name.deadline"
  if [ ! -f "$df" ]; then
    echo "[autostop $(date '+%F %T')] $name БЕЗ дедлайна (сирота) — СНОШУ"
    gcloud container clusters delete "$name" --zone $ZONE --project $PROJECT --quiet \
      && echo "[autostop] $name удалён (сирота)" || echo "[autostop] СНОС $name ПРОВАЛЕН — руками!"
    continue
  fi
  dl=$(cat "$df")
  if [ "$now" -ge "$dl" ]; then
    echo "[autostop $(date '+%F %T')] $name прошёл дедлайн ($(date -d @$dl +%H:%M)) — СНОШУ"
    gcloud container clusters delete "$name" --zone $ZONE --project $PROJECT --quiet \
      && { echo "[autostop] $name удалён (дедлайн)"; rm -f "$df" "out/$name.ttl.pid"; } \
      || echo "[autostop] СНОС $name ПРОВАЛЕН — руками!"
  else
    echo "[autostop $(date '+%F %T')] $name жив до $(date -d @$dl +%H:%M) — ок"
  fi
done < <(gcloud container clusters list --project $PROJECT --format='value(name)' 2>/dev/null)

orph=$(gcloud compute instances list --project $PROJECT --format='value(name)' 2>/dev/null | wc -l)
[ "$orph" -gt 0 ] && echo "[autostop $(date '+%F %T')] ВНИМАНИЕ: $orph осиротевших instances вне кластеров"
[ "$found" = 0 ] && echo "[autostop $(date '+%F %T')] кластеров нет — чисто"
exit 0
