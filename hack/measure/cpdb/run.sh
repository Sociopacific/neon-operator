#!/usr/bin/env bash
# 1.1/D.12 — оркестрация измерения профиля CP-БД (план docs/plans/1.1.md).
# Подкоманды: up | seed | A | B | C | D | E | budget-watch | advisory-demo | down
# Сценарии берут EXCLUSIVE L1-flock (/var/lock/neon-stand.lock): nightly-гейт не должен
# стартовать kind-e2e посреди замера p99 (тишина хоста — методическое требование §4.4).
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"

PG_IMAGE="${PG_IMAGE:-postgres:17}"
BOUNCER_IMAGE="${BOUNCER_IMAGE:-localhost:5000/neon-compute-node-v17:8f60b04}"
NET=cpdb-net
PGDATA_DIR="${PGDATA_DIR:-$HOME/cpdb-data}"
PGPASS=cpdb-secret
OUT="${OUT:-out}"
DIRECT_DSN="postgres://postgres:${PGPASS}@127.0.0.1:55432/cpdb"
POOLED_DSN="postgres://postgres:${PGPASS}@127.0.0.1:56432/cpdb?default_query_exec_mode=simple_protocol"

with_l1() { # сценарии — под exclusive стенд-локом
  exec {l1}>/var/lock/neon-stand.lock
  flock -w 120 "$l1" || { echo "ERROR: стенд-лок занят (e2e/gate бежит?)" >&2; exit 1; }
}

host_meta() {
  mkdir -p "$OUT"
  { echo "date: $(date -u +%FT%TZ)"; echo "load: $(cat /proc/loadavg)"; echo "nproc: $(nproc)";
    free -g | sed -n 2p; } > "$OUT/host-$1.txt"
}

case "${1:-}" in
up)
  docker network create $NET 2>/dev/null || true
  mkdir -p "$PGDATA_DIR"
  docker run -d --name cpdb-pg --network $NET -p 127.0.0.1:55432:5432 \
    -e POSTGRES_PASSWORD=$PGPASS -e POSTGRES_DB=cpdb \
    -v "$PGDATA_DIR":/var/lib/postgresql/data \
    "$PG_IMAGE" -c synchronous_commit=on -c shared_buffers=4GB -c max_connections=300
  until docker exec cpdb-pg pg_isready -U postgres -q 2>/dev/null; do sleep 1; done
  # userlist для PgBouncer — SCRAM-верификатор из pg_shadow (НЕ plaintext)
  VERIFIER="$(docker exec cpdb-pg psql -U postgres -Atc "SELECT passwd FROM pg_shadow WHERE usename='postgres'")"
  printf '"postgres" "%s"\n' "$VERIFIER" > userlist.txt
  # host=IP, не имя: search-домен хоста — Cloudflare-wildcard (урок 0.4b-ii) — резолвил cpdb-pg
  # в публичный IPv6 на НОВЫХ server-коннектах под штормом (server_login_retry)
  PGIP="$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' cpdb-pg)"
  sed "s/host=cpdb-pg/host=$PGIP/" pgbouncer.ini > pgbouncer.run.ini
  docker run -d --name cpdb-bouncer --network $NET -p 127.0.0.1:56432:6432 \
    -v "$PWD/pgbouncer.run.ini":/etc/pgbouncer/pgbouncer.ini:ro \
    -v "$PWD/userlist.txt":/etc/pgbouncer/userlist.txt:ro \
    --entrypoint /usr/local/bin/pgbouncer "$BOUNCER_IMAGE" /etc/pgbouncer/pgbouncer.ini
  sleep 2
  docker exec -i cpdb-pg psql -U postgres -d cpdb -q -v ON_ERROR_STOP=1 -f /dev/stdin < schema.sql
  echo "OK: cpdb-pg (:55432 direct), cpdb-bouncer (:56432 pooled), schema applied"
  ;;
seed)
  ./cpdb -mode seed -direct-dsn "$DIRECT_DSN"
  # дисциплина fenced-транзакций §4.3: statement_timeout на рабочих сессиях (НЕ при сидинге)
  docker exec cpdb-pg psql -U postgres -c "ALTER DATABASE cpdb SET statement_timeout = '1s'"
  docker exec cpdb-pg psql -U postgres -d cpdb -c "SELECT relname, pg_size_pretty(pg_total_relation_size(oid)) FROM pg_class WHERE relkind IN ('r','p') AND relnamespace='public'::regnamespace ORDER BY pg_total_relation_size(oid) DESC LIMIT 12"
  ;;
up-ha) # синхронная реплика — НОРМАТИВ §4.4 для HA: write-классы мерить и с ней (ревью 1.1 F3)
  docker exec cpdb-pg psql -U postgres -c "CREATE ROLE repl REPLICATION LOGIN PASSWORD 'repl-secret'" 2>/dev/null || true
  docker exec cpdb-pg bash -c "grep -q 'host replication repl' /var/lib/postgresql/data/pg_hba.conf || echo 'host replication repl 172.16.0.0/12 scram-sha-256' >> /var/lib/postgresql/data/pg_hba.conf"
  docker exec cpdb-pg psql -U postgres -c "SELECT pg_reload_conf()" >/dev/null
  # chmod 700 обязателен: анонимный volume даёт 0755, postgres отказывается стартовать (а
  # pg_basebackup права каталога не правит) — без него реплика умирает молча, а «стримом»
  # остаётся сам pg_basebackup
  docker run -d --name cpdb-replica --network $NET --user postgres -e PGPASSWORD=repl-secret \
    --entrypoint bash "$PG_IMAGE" -c "pg_basebackup -d 'host=cpdb-pg user=repl application_name=r1' \
      -D /var/lib/postgresql/data -R -X stream && chmod 700 /var/lib/postgresql/data \
      && exec postgres -D /var/lib/postgresql/data -c max_connections=300"
      # standby требует max_connections >= праймери (у нас 300)
  # ЖДЁМ САМУ РЕПЛИКУ, не стрим: pg_basebackup -X stream тоже state='streaming' и тоже r1, но
  # flush не репортит — включить quorum до конца бэкапа = вечный COMMIT-wait (урок первого прогона).
  # С таймаутом и проверкой живости контейнера (урок третьего: мёртвая реплика = вечная петля).
  ok=0
  for i in $(seq 1 90); do
    docker ps --format '{{.Names}}' | grep -q '^cpdb-replica$' \
      || { echo "ERROR: контейнер реплики умер:" >&2; docker logs cpdb-replica 2>&1 | tail -3 >&2; exit 1; }
    if docker exec cpdb-replica pg_isready -U postgres -q 2>/dev/null; then ok=1; break; fi
    sleep 2
  done
  [ "$ok" = "1" ] || { echo "ERROR: реплика не готова за 180 с" >&2; exit 1; }
  for i in $(seq 1 40); do # бэкап-стрим закрылся, зомби-сендеры отмирают ≤ wal_sender_timeout 60 с
    N="$(docker exec cpdb-pg psql -U postgres -Atc "SELECT count(*) FROM pg_stat_replication WHERE state='streaming'")"
    [ "$N" = "1" ] && break; sleep 3
  done
  [ "$N" = "1" ] || { echo "ERROR: walreceiver'ов $N (ожидался 1)" >&2; exit 1; }
  # ALTER SYSTEM нельзя в транзакции — отдельными -c (psql -c с ; делает implicit-транзакцию)
  docker exec cpdb-pg psql -U postgres -c "ALTER SYSTEM SET synchronous_standby_names = 'ANY 1 (r1)'" >/dev/null
  docker exec cpdb-pg psql -U postgres -c "SELECT pg_reload_conf()" >/dev/null
  sleep 2
  docker exec cpdb-pg psql -U postgres -Atc "SELECT application_name, sync_state FROM pg_stat_replication"
  ;;
ha-off) # вернуть конфигурацию без реплики
  docker exec cpdb-pg psql -U postgres -c "ALTER SYSTEM RESET synchronous_standby_names" >/dev/null
  docker exec cpdb-pg psql -U postgres -c "SELECT pg_reload_conf()" >/dev/null
  docker rm -f cpdb-replica 2>/dev/null || true
  ;;
A) # смесь 10 мин устойчиво
  with_l1; host_meta A
  ./cpdb -mode mix -duration 10m -label A -out "$OUT" -dsn "$POOLED_DSN" -direct-dsn "$DIRECT_DSN"
  ;;
B) # коррелированный wake-шторм поверх смеси: 4 плато по 60 с (период 120 с) → 8 мин
  with_l1; host_meta B
  "$0" budget-watch "$OUT/B-pools.csv" 480 &  WATCH=$!
  ./cpdb -mode storm -duration 8m -label B -out "$OUT" -dsn "$POOLED_DSN" -direct-dsn "$DIRECT_DSN"
  wait $WATCH || true
  ;;
C) # ramp connect-резолюций 200→3200/с, 5 ступеней по 60 с
  with_l1; host_meta C
  ./cpdb -mode ramp -duration 5m -label C -out "$OUT" -dsn "$POOLED_DSN" -direct-dsn "$DIRECT_DSN"
  ;;
D) # partition detach/drop под смесью (события таймстемпятся для корреляции с таймлайном)
  with_l1; host_meta D
  ./cpdb -mode mix -duration 6m -label D -out "$OUT" -dsn "$POOLED_DSN" -direct-dsn "$DIRECT_DSN" &  RUN=$!
  PSQL="docker exec cpdb-pg psql -U postgres -d cpdb -c"
  { sleep 120; echo "EVENT $(date -u +%FT%TZ) detach-concurrently operations_mminus3";
    $PSQL "ALTER TABLE operations DETACH PARTITION operations_mminus3 CONCURRENTLY";
    sleep 30;  echo "EVENT $(date -u +%FT%TZ) drop operations_mminus3";
    $PSQL "DROP TABLE operations_mminus3";
    sleep 30;  echo "EVENT $(date -u +%FT%TZ) detach-plain audit_mminus3";
    $PSQL "ALTER TABLE audit DETACH PARTITION audit_mminus3";
    sleep 30;  echo "EVENT $(date -u +%FT%TZ) drop audit_mminus3";
    $PSQL "DROP TABLE audit_mminus3"; } | tee "$OUT/D-events.log"
  wait $RUN
  ;;
Bha) # шторм на конфигурации с СИНХРОННОЙ репликой (норматив §4.4; требует up-ha) — ревью F3
  with_l1; host_meta Bha
  # гейты: РОВНО один стрим (зомби-walreceiver с тем же именем крадёт quorum-ack — урок первого
  # прогона: подвисший standby = полный стоп CP-БД, в т.ч. чтений через пулер) + write-смоук
  STREAMS="$(docker exec cpdb-pg psql -U postgres -Atc "SELECT count(*) FROM pg_stat_replication")"
  [ "$STREAMS" = "1" ] || { echo "ERROR: walreceiver'ов $STREAMS (ожидался ровно 1) — зомби-стрим?" >&2; exit 1; }
  SYNC="$(docker exec cpdb-pg psql -U postgres -Atc "SELECT count(*) FROM pg_stat_replication WHERE sync_state IN ('sync','quorum')")"
  [ "$SYNC" = "1" ] || { echo "ERROR: синхронной реплики нет — сначала ./run.sh up-ha" >&2; exit 1; }
  timeout 10 docker exec cpdb-pg psql -U postgres -d cpdb -c \
    "CREATE TABLE IF NOT EXISTS ha_smoke(i int); INSERT INTO ha_smoke VALUES (1); DROP TABLE ha_smoke" \
    || { echo "ERROR: write-смоук под sync-rep не прошёл за 10 с — коммиты не ack'аются" >&2; exit 1; }
  "$0" budget-watch "$OUT/Bha-pools.csv" 230 &  WATCH=$!
  ./cpdb -mode storm -duration 4m -label Bha -out "$OUT" -dsn "$POOLED_DSN" -direct-dsn "$DIRECT_DSN"
  wait $WATCH || true
  ;;
D2) # AEL-конвой (ревью F4): plain DETACH за долгим читателем; lock_timeout — операционная рекомендация
  with_l1; host_meta D2
  ./cpdb -mode mix -duration 5m -label D2 -out "$OUT" -dsn "$POOLED_DSN" -direct-dsn "$DIRECT_DSN" &  RUN=$!
  PSQL="docker exec cpdb-pg psql -U postgres -d cpdb"
  ( sleep 30
    echo "EVENT $(date -u +%FT%TZ) long-reader-start (REPEATABLE READ, 120 с)"
    $PSQL -c "SET statement_timeout=0; BEGIN ISOLATION LEVEL REPEATABLE READ; SELECT count(*) FROM operations; SELECT pg_sleep(120); COMMIT;" &
    sleep 10
    echo "EVENT $(date -u +%FT%TZ) detach-plain-with-lock-timeout (ожидаемо: ошибка через 2 с — крон обязан ретраить)"
    $PSQL -c "SET statement_timeout=0; SET lock_timeout='2s'; ALTER TABLE operations DETACH PARTITION operations_mminus2;" || echo "EVENT $(date -u +%FT%TZ) detach-lock-timeout-fired (это ИСКОМОЕ поведение)"
    sleep 10
    echo "EVENT $(date -u +%FT%TZ) detach-plain-no-timeout (встаёт в AEL-очередь — КОНВОЙ вставок до конца читателя)"
    $PSQL -c "SET statement_timeout=0; ALTER TABLE operations DETACH PARTITION operations_mminus2;"
    echo "EVENT $(date -u +%FT%TZ) detach-plain-completed (читатель кончился)"
    wait ) | tee "$OUT/D2-events.log"
  wait $RUN
  ;;
E) # worst-case: смесь + fio-шум на том же томе (direct IO + fdatasync; ревью F1)
  with_l1; host_meta E
  sudo fio --name=noise --directory="$PGDATA_DIR" --rw=randwrite --bs=8k --size=2g --numjobs=2 \
      --time_based --runtime=360 --direct=1 --fdatasync=32 --ioengine=libaio --iodepth=16 \
      --output="$OUT/E-fio.log" &  FIO=$!
  ./cpdb -mode mix -duration 6m -label E -out "$OUT" -dsn "$POOLED_DSN" -direct-dsn "$DIRECT_DSN"
  wait $FIO
  grep -q "WRITE: bw=" "$OUT/E-fio.log" || { echo "ERROR: fio не сгенерировал IO — сценарий E недействителен" >&2; exit 1; }
  grep "WRITE: bw=" "$OUT/E-fio.log"
  sudo rm -f "$PGDATA_DIR"/noise.*
  ;;
budget-watch) # $2=csv $3=секунды: коннекты + cl_waiting/maxwait (насыщение пула — ревью F7) раз в 10 с
  CSV="${2:?csv}"; SECS="${3:?seconds}"
  echo "ts,bouncer_server_conns,bouncer_client_conns,cl_waiting,maxwait_s,pg_total_backends" > "$CSV"
  BPSQL=(docker exec -e PGPASSWORD=$PGPASS cpdb-bouncer psql -h 127.0.0.1 -p 6432 -U postgres -d pgbouncer -Atc)
  for ((i=0; i<SECS/10; i++)); do
    SV="$("${BPSQL[@]}" 'SHOW SERVERS' 2>/dev/null | wc -l || echo NA)"
    CL="$("${BPSQL[@]}" 'SHOW CLIENTS' 2>/dev/null | grep -c '|cpdb|' || echo NA)"
    PW="$("${BPSQL[@]}" 'SHOW POOLS' 2>/dev/null | awk -F'|' '$1=="cpdb"{print $4","$14; exit}' || echo NA,NA)"
    PGB="$(docker exec cpdb-pg psql -U postgres -Atc 'SELECT count(*) FROM pg_stat_activity' 2>/dev/null || echo NA)"
    echo "$(date -u +%FT%TZ),$SV,$CL,$PW,$PGB" >> "$CSV"
    sleep 10
  done
  ;;
advisory-demo) # negative-кейс: advisory lock через transaction-пулер ЛОМАЕТСЯ (подтверждение N×1-дизайна §4.4)
  echo "— берём session-level advisory lock через transaction-пулер и рвём клиента —"
  docker run --rm --network $NET "$PG_IMAGE" psql "postgres://postgres:${PGPASS}@cpdb-bouncer:6432/cpdb" \
    -c "SELECT pg_advisory_lock(99,1)" >/dev/null
  sleep 1
  LEFT="$(docker exec cpdb-pg psql -U postgres -d cpdb -Atc "SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND classid=99")"
  echo "локов classid=99 после смерти клиента: $LEFT (ожидаемо 1 = УТЁК на пуловом server-коннекте — локи через transaction-пулер некорректны)"
  docker exec cpdb-pg psql -U postgres -d cpdb -Atc "SELECT pg_terminate_backend(pid) FROM pg_locks l JOIN pg_stat_activity a USING (pid) WHERE l.locktype='advisory' AND l.classid=99" >/dev/null || true
  ;;
down)
  docker rm -f cpdb-bouncer cpdb-pg 2>/dev/null || true
  docker network rm $NET 2>/dev/null || true
  echo "down (данные в $PGDATA_DIR сохранены; rm -rf вручную)"
  ;;
*)
  echo "usage: $0 up|seed|up-ha|ha-off|A|B|Bha|C|D|D2|E|budget-watch|advisory-demo|down" >&2; exit 2 ;;
esac
