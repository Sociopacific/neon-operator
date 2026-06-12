#!/usr/bin/env bash
# 1.7 — слой «в» контроля трат: кластер старше MAX_AGE_H часов = забытый → снести + кричать.
# usage: watchdog.sh [check]   |   watchdog.sh install   (крон каждые 30 мин)
set -euo pipefail
cd "$(dirname "$0")"; source ./env.sh
MAX_AGE_H=${MAX_AGE_H:-8}
LOG=out/watchdog.log

if [ "${1:-check}" = install ]; then
  line="*/30 * * * * /usr/bin/env bash $(pwd)/watchdog.sh check >> $(pwd)/$LOG 2>&1"
  { crontab -l 2>/dev/null | grep -v "cloud/watchdog.sh" || true; echo "$line"; } | crontab -
  echo "крон установлен: $line"; exit 0
fi

now=$(date +%s); found=0
while IFS=$'\t' read -r name created; do
  [ -z "$name" ] && continue; found=1
  age_h=$(( (now - $(date -d "$created" +%s)) / 3600 ))
  if [ "$age_h" -ge "$MAX_AGE_H" ]; then
    echo "[watchdog $(date '+%F %T')] $name старше ${MAX_AGE_H}ч (${age_h}ч) — СНОШУ"
    gcloud container clusters delete "$name" --zone $ZONE --project $PROJECT --quiet \
      && echo "[watchdog] $name удалён" || echo "[watchdog] УДАЛЕНИЕ $name ПРОВАЛИЛОСЬ — ручное вмешательство!"
  else
    echo "[watchdog $(date '+%F %T')] $name живёт ${age_h}ч/<${MAX_AGE_H}ч — ок"
  fi
done < <(gcloud container clusters list --project $PROJECT --format=$'value(name,createTime)' 2>/dev/null)

# подвисшие одиночные VM/диски вне кластеров (после delete их быть не должно)
orph=$(gcloud compute instances list --project $PROJECT --format='value(name)' 2>/dev/null | wc -l)
[ "$orph" -gt 0 ] && echo "[watchdog $(date '+%F %T')] ВНИМАНИЕ: $orph осиротевших instances"
[ "$found" = 0 ] && echo "[watchdog $(date '+%F %T')] кластеров нет — чисто"
exit 0
