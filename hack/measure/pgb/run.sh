#!/usr/bin/env bash
# 1.4/D.6 — оркестрация замеров PgBouncer-флота (план docs/plans/1.4.md).
# Подкоманды: backend | extract | m1 | m2 | m3 | m4 | m4b | m5 | m6 | m7 | m8 | kill-fleet | down
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
WORK="${WORK:-/tmp/pgb-fleet}"
BIN="$WORK/bin"
OUT="${OUT:-out}"
BACKEND_PORT=55434
PGPASS=pgb-secret
export PGPASSWORD=$PGPASS

pgb() { LD_LIBRARY_PATH="$BIN" "$BIN/pgbouncer" "$@"; }
adm() { # psql к админ-консоли инстанса $1 (остальное — команда)
  local i="$1"; shift
  psql -h "$WORK/i$i" -p 6432 -U app -d pgbouncer -tAc "$1"
}
appq() { local i="$1"; shift; psql -h "$WORK/i$i" -p 6432 -U app -d app -tAc "$1"; }

spawn_one() { # $1=i; печатает миллисекунды spawn→ready
  local i="$1" d="$WORK/i$i" t0 t1
  t0=$(date +%s%6N)
  pgb -d "$d/pgbouncer.ini" 2>/dev/null
  for _ in $(seq 1 5000); do
    [ -S "$d/.s.PGSQL.6432" ] && psql -h "$d" -p 6432 -U app -d pgbouncer -tAc "SHOW VERSION" >/dev/null 2>&1 && break
  done
  t1=$(date +%s%6N)
  echo "scale=3; ($t1-$t0)/1000" | bc
}

case "${1:-}" in
extract)
  mkdir -p "$BIN" "$OUT"
  docker create --name pgbx localhost:5000/neon-compute-node-v17:8f60b04 >/dev/null
  docker cp pgbx:/usr/local/bin/pgbouncer "$BIN/pgbouncer"
  docker cp -L pgbx:/usr/lib/x86_64-linux-gnu/libevent-2.1.so.7 "$BIN/libevent-2.1.so.7"
  docker rm pgbx >/dev/null
  pgb --version
  ;;
backend)
  docker rm -f pgb-pg 2>/dev/null || true
  docker run -d --name pgb-pg -p 127.0.0.1:$BACKEND_PORT:5432 \
    -e POSTGRES_PASSWORD=$PGPASS -e POSTGRES_DB=app postgres:17 -c max_connections=400 >/dev/null
  until docker exec pgb-pg pg_isready -U postgres -q 2>/dev/null; do sleep 1; done
  docker exec pgb-pg psql -U postgres -c "CREATE ROLE app LOGIN PASSWORD '$PGPASS'" >/dev/null
  docker exec pgb-pg psql -U postgres -d app -c "GRANT ALL ON SCHEMA public TO app" >/dev/null
  mkdir -p "$WORK"
  docker exec pgb-pg psql -U postgres -Atc "SELECT passwd FROM pg_shadow WHERE usename='app'" > "$WORK/verifier.txt"
  echo "OK: backend на :$BACKEND_PORT, верификатор снят"
  ;;
m1) # spawn→ready ×100 (последовательно)
  ./gen.sh 100; mkdir -p "$OUT"
  echo "i,ms" > "$OUT/m1-spawn.csv"
  for i in $(seq 1 100); do
    echo "$i,$(spawn_one "$i")" >> "$OUT/m1-spawn.csv"
  done
  python3 -c "
import csv
v=sorted(float(r['ms']) for r in csv.DictReader(open('$OUT/m1-spawn.csv')))
print(f'M1 spawn→ready n={len(v)}: p50={v[len(v)//2]:.1f}ms p99={v[int(len(v)*.99)]:.1f}ms max={v[-1]:.1f}ms')"
  ;;
m2) # плотность/PSS на ступенях (m1 уже поднял 100)
  ./gen.sh 1000; mkdir -p "$OUT"
  echo "n,pss_total_kb,pss_per_inst_kb,fds" > "$OUT/m2-density.csv"
  for STEP in 100 500 1000; do
    for i in $(seq 1 "$STEP"); do
      [ -f "$WORK/i$i/pid" ] && kill -0 "$(cat "$WORK/i$i/pid")" 2>/dev/null && continue
      pgb -d "$WORK/i$i/pgbouncer.ini" 2>/dev/null
    done
    sleep 3
    TOT=0; CNT=0; FDS=0
    for i in $(seq 1 "$STEP"); do
      pid="$(cat "$WORK/i$i/pid" 2>/dev/null)" || continue
      p="$(awk '/^Pss:/{print $2}' /proc/$pid/smaps_rollup 2>/dev/null)" || continue
      TOT=$((TOT+p)); CNT=$((CNT+1))
      FDS=$((FDS + $(ls /proc/$pid/fd 2>/dev/null | wc -l)))
    done
    echo "$CNT,$TOT,$((TOT/CNT)),$FDS" >> "$OUT/m2-density.csv"
    echo "  n=$CNT pss=$((TOT/1024))MB per-inst=$((TOT/CNT))KB fds=$FDS"
  done
  ;;
m3) # стоимость поллинга 10³ (Go-поллер)
  mkdir -p "$OUT"
  ./poller/poller -work "$WORK" -n 1000 -interval 1s -sweeps 30 -out "$OUT/m3-poll-1s.json"
  ./poller/poller -work "$WORK" -n 1000 -interval 250ms -sweeps 60 -out "$OUT/m3-poll-250ms.json"
  cat "$OUT"/m3-poll-*.json
  ;;
m4) # wake-on-statement ×20: PAUSE → stmt висит → поллер ловит cl_waiting → RESUME
  mkdir -p "$OUT"
  echo "iter,t_total_ms,t_detect_ms" > "$OUT/m4-wake.csv"
  for it in $(seq 1 20); do
    I=$((it % 50 + 1))
    adm "$I" "PAUSE app" >/dev/null
    T0=$(date +%s%3N)
    ( psql -h "$WORK/i$I" -p 6432 -U app -d app -tAc "SELECT 1" >/dev/null 2>&1; echo $(date +%s%3N) > /tmp/pgb-m4-done ) &
    CLIENT=$!
    # поллер-цикл агента: тик 250 мс по cl_waiting
    DET=""
    for _ in $(seq 1 40); do
      W="$(adm "$I" "SHOW POOLS" | awk -F'|' '$1=="app" && $2=="app" {print $4}')"
      [ "${W:-0}" -ge 1 ] 2>/dev/null && { DET=$(date +%s%3N); break; }
      sleep 0.25
    done
    sleep 0.5  # модель «wake compute» — RESUME не должен гоняться с логином клиента (см. results: race)
    adm "$I" "RESUME app" >/dev/null
    wait $CLIENT
    T1=$(cat /tmp/pgb-m4-done)
    echo "$it,$((T1-T0)),$(( ${DET:-$T1} - T0 ))" >> "$OUT/m4-wake.csv"
  done
  python3 -c "
import csv
rows=list(csv.DictReader(open('$OUT/m4-wake.csv')))
tt=sorted(int(r['t_total_ms']) for r in rows); td=sorted(int(r['t_detect_ms']) for r in rows)
print(f'M4 wake-on-statement n={len(tt)}: total p50={tt[len(tt)//2]}ms max={tt[-1]}ms; detect p50={td[len(td)//2]}ms')"
  ;;
m4b) # deep-cold: query_wait_timeout=5s, RESUME не приходит 10 с — что видит клиент
  I=201; ./gen.sh 201 >/dev/null
  sed -i 's/query_wait_timeout = 120/query_wait_timeout = 5/' "$WORK/i$I/pgbouncer.ini"
  [ -f "$WORK/i$I/pid" ] && kill "$(cat "$WORK/i$I/pid")" 2>/dev/null && sleep 1 || true
  pgb -d "$WORK/i$I/pgbouncer.ini" 2>/dev/null; sleep 1
  adm "$I" "PAUSE app" >/dev/null
  T0=$(date +%s%3N)
  OUTPUT="$(psql -h "$WORK/i$I" -p 6432 -U app -d app -tAc "SELECT 1" 2>&1)" || true
  T1=$(date +%s%3N)
  adm "$I" "RESUME app" >/dev/null || true
  echo "M4b deep-cold: через $((T1-T0)) мс клиент получил: $OUTPUT" | tee "$OUT/m4b.txt"
  ;;
m5) # массовый wake: одновременный спавн 300 свежих (i1001..i1300); per-instance ready CSV
  ./gen.sh 1300 >/dev/null; mkdir -p "$OUT"
  for i in $(seq 1001 1300); do rm -f "$WORK/i$i/pid"; done
  T0=$(date +%s%3N)
  for i in $(seq 1001 1300); do
    ( pgb -d "$WORK/i$i/pgbouncer.ini" 2>/dev/null ) &
  done
  wait
  echo "i,ready_ms" > "$OUT/m5-ready.csv"
  # per-instance готовность: параллельные пробы, таймстемп первого успешного ответа
  seq 1001 1300 | xargs -P 64 -I{} bash -c '
    for _ in $(seq 1 2000); do
      PGPASSWORD='"$PGPASS"' psql -h '"$WORK"'/i{} -p 6432 -U app -d pgbouncer -tAc "SHOW VERSION" >/dev/null 2>&1 && { echo "{},$(date +%s%3N)"; exit 0; }
    done; echo "{},TIMEOUT"' >> "$OUT/m5-ready.csv"
  python3 - "$T0" "$OUT/m5-ready.csv" <<'PYEOF2'
import sys, csv
t0=int(sys.argv[1]); rows=[r for r in csv.reader(open(sys.argv[2])) if r and r[0].isdigit()]
ok=sorted(int(r[1])-t0 for r in rows if r[1]!="TIMEOUT")
print(f"M5 шторм 300: готовы {len(ok)}/300; ready p50={ok[len(ok)//2]}ms p99={ok[int(len(ok)*.99)]}ms max={ok[-1]}ms (включая стоимость параллельной пробы)")
PYEOF2
  ;;
m6) # RELOAD под живым соединением (#1157)
  docker exec pgb-pg psql -U postgres -c "CREATE ROLE app2 LOGIN PASSWORD '$PGPASS'" >/dev/null 2>&1 || true
  I=1
  psql -h "$WORK/i$I" -p 6432 -U app -d app -c "SELECT pg_sleep(0)" >/dev/null
  ( psql -h "$WORK/i$I" -p 6432 -U app -d app -tAc "SELECT pg_sleep(8), 'SURVIVED'" & echo $! > /tmp/pgb-m6.pid )
  sleep 1
  docker exec pgb-pg psql -U postgres -c "CREATE ROLE app2 LOGIN PASSWORD '$PGPASS'" >/dev/null 2>&1 || true
  V="$(cat "$WORK/verifier.txt")"
  V2="$(docker exec pgb-pg psql -U postgres -Atc "SELECT passwd FROM pg_shadow WHERE usename='app2'")"
  # verifier-identity (инвариант RFC): для SCRAM pass-through верификатор в auth_file обязан быть
  # байт-в-байт верификатором БЭКЕНДА (та же соль), не «верификатором того же пароля»
  printf '"app" "%s"\n"app2" "%s"\n' "$V" "$V2" > "$WORK/i$I/auth.txt"
  adm "$I" "RELOAD" >/dev/null
  sleep 8
  echo "M6: RELOAD выполнен под живым соединением; лог инстанса:"; tail -2 "$WORK/i$I/log" | head -2
  psql -h "$WORK/i$I" -p 6432 -U app2 -d app -tAc "SELECT 'app2-works'" | tee "$OUT/m6.txt"
  ;;
m7) # prepared statements в transaction mode: лимит 0 (референс пина) vs 200
  I=202; ./gen.sh 202 >/dev/null; mkdir -p "$OUT"
  for LIM in 0 200; do
    sed -i "/max_prepared_statements/d" "$WORK/i$I/pgbouncer.ini"
    echo "max_prepared_statements = $LIM" >> "$WORK/i$I/pgbouncer.ini"
    [ -f "$WORK/i$I/pid" ] && kill "$(cat "$WORK/i$I/pid")" 2>/dev/null && sleep 1 || true
    pgb -d "$WORK/i$I/pgbouncer.ini" 2>/dev/null; sleep 1
    printf '\\parse stmt1\nSELECT 41+1;\n\\bind_named stmt1 \\g\n' | \
      docker run --rm -i -v "$WORK:$WORK" -e PGPASSWORD=$PGPASS postgres:17 \
        psql -h "$WORK/i$I" -p 6432 -U app -d app -tA > /tmp/pgb-m7.out 2>&1 || true
    if grep -q '^42$' /tmp/pgb-m7.out; then
      echo "  лимит $LIM: named-prepare РАБОТАЕТ"
    else
      echo "  лимит $LIM: ОТКАЗ — $(tail -1 /tmp/pgb-m7.out | cut -c1-100)"
    fi
  done | tee "$OUT/m7.txt"
  ;;
m8) # добавленная латентность: pgbench -S напрямую vs через пулер (TCP, scram)
  I=203; ./gen.sh 203 >/dev/null; mkdir -p "$OUT"
  sed -i 's/^listen_addr =$/listen_addr = 127.0.0.1/; s/^listen_port = 6432$/listen_port = 26432/' "$WORK/i$I/pgbouncer.ini"
  [ -f "$WORK/i$I/pid" ] && kill "$(cat "$WORK/i$I/pid")" 2>/dev/null && sleep 1 || true
  pgb -d "$WORK/i$I/pgbouncer.ini" 2>/dev/null; sleep 1
  docker run --rm --network=host -e PGPASSWORD=$PGPASS postgres:17     pgbench -h 127.0.0.1 -p $BACKEND_PORT -U app -d app -i -s 1 >/dev/null 2>&1
  { for P in $BACKEND_PORT 26432; do
      LBL=direct; [ "$P" = "26432" ] && LBL=pooled
      docker run --rm --network=host -e PGPASSWORD=$PGPASS postgres:17         pgbench -h 127.0.0.1 -p $P -U app -d app -n -S -c 1 -T 10 2>/dev/null |         grep -E "latency average|tps" | sed "s/^/  $LBL: /"
    done; } | tee "$OUT/m8.txt"
  ;;
m7b) # prepared под МУЛЬТИПЛЕКСИРОВАНИЕМ (конкуренция 4 > pool 2) — дискриминирующий тест
  I=202; ./gen.sh 202 >/dev/null; mkdir -p "$OUT"
  sed -i 's/^listen_addr =$/listen_addr = 127.0.0.1/; s/^listen_port = 6432$/listen_port = 26433/' "$WORK/i$I/pgbouncer.ini"
  for LIM in 0 200; do
    sed -i "/max_prepared_statements/d" "$WORK/i$I/pgbouncer.ini"
    echo "max_prepared_statements = $LIM" >> "$WORK/i$I/pgbouncer.ini"
    [ -f "$WORK/i$I/pid" ] && kill "$(cat "$WORK/i$I/pid")" 2>/dev/null && sleep 0.5 || true
    pgb -d "$WORK/i$I/pgbouncer.ini" 2>/dev/null; sleep 0.5
    R=$(docker run --rm --network=host -e PGPASSWORD=$PGPASS postgres:17       pgbench -h 127.0.0.1 -p 26433 -U app -d app -n -S -M prepared -c 4 -t 50 2>&1 | grep -E "tps|ERROR" | head -1 || true)
    echo "  лимит $LIM (конкуренция 4 > pool 2): $R"
  done | tee "$OUT/m7b.txt"
  ;;
m4r) # race-репро (ревью F1): RESUME сразу после детекта, verbose-лог, server_login_retry default vs 1s
  mkdir -p "$OUT"
  for SLR in default 1; do
    I=31; ./gen.sh 31 >/dev/null
    sed -i "/server_login_retry/d; /^verbose/d" "$WORK/i$I/pgbouncer.ini"
    echo "verbose = 1" >> "$WORK/i$I/pgbouncer.ini"
    [ "$SLR" = "1" ] && echo "server_login_retry = 1" >> "$WORK/i$I/pgbouncer.ini"
    [ -f "$WORK/i$I/pid" ] && kill "$(cat "$WORK/i$I/pid")" 2>/dev/null && sleep 0.5 || true
    : > "$WORK/i$I/log"
    pgb -d "$WORK/i$I/pgbouncer.ini" 2>/dev/null; sleep 0.5
    for it in 1 2 3 4 5; do
      adm "$I" "PAUSE app" >/dev/null
      T0=$(date +%s%3N)
      ( psql -h "$WORK/i$I" -p 6432 -U app -d app -tAc "SELECT 1" >/dev/null 2>&1; echo $(date +%s%3N) > /tmp/pgb-m4r ) &
      C=$!
      adm "$I" "RESUME app" >/dev/null  # НЕМЕДЛЕННО — гонка с логином клиента
      wait $C; T1=$(cat /tmp/pgb-m4r)
      echo "m4r slr=$SLR it=$it total=$((T1-T0))ms"
    done
    grep -iE "login failed|retry" "$WORK/i$I/log" | head -3 || echo "  (без login-failed строк)"
  done | tee "$OUT/m4r.txt"
  ;;
kill-fleet)
  pkill -f "$BIN/pgbouncer" 2>/dev/null || true
  sleep 1; pgrep -cf "$BIN/pgbouncer" || echo "0 инстансов"
  ;;
down)
  "$0" kill-fleet || true
  docker rm -f pgb-pg 2>/dev/null || true
  rm -rf "$WORK"
  echo down
  ;;
*) echo "usage: $0 extract|backend|m1|m2|m3|m4|m4b|m5|m6|m7|m8|kill-fleet|down" >&2; exit 2 ;;
esac
