#!/usr/bin/env bash
# 1.4/D.6 — генерация N single-tenant микро-инстансов PgBouncer (unix-сокеты, scram, общий бэкенд).
set -euo pipefail
N="${1:?N инстансов}"
WORK="${WORK:-/tmp/pgb-fleet}"
BACKEND_PORT="${BACKEND_PORT:-55434}"
VERIFIER_FILE="$WORK/verifier.txt" # SCRAM-верификатор юзера app из pg_shadow

mkdir -p "$WORK"
V="$(cat "$VERIFIER_FILE")"
for i in $(seq 1 "$N"); do
  d="$WORK/i$i"
  [ -f "$d/pgbouncer.ini" ] && continue
  mkdir -p "$d"
  printf '"app" "%s"\n' "$V" > "$d/auth.txt"
  cat > "$d/pgbouncer.ini" <<EOF
[databases]
app = host=127.0.0.1 port=$BACKEND_PORT dbname=app pool_size=2
[pgbouncer]
listen_addr =
unix_socket_dir = $d
listen_port = 6432
auth_type = scram-sha-256
auth_file = $d/auth.txt
pool_mode = transaction
max_client_conn = 100
default_pool_size = 2
admin_users = app
query_wait_timeout = 120
log_connections = 0
log_disconnections = 0
logfile = $d/log
pidfile = $d/pid
EOF
done
echo "OK: конфиги $N инстансов в $WORK"
