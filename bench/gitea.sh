#!/usr/bin/env bash
# One validation run of Gitea: bench/gitea.sh PAIR_DIR OUT_DIR SEED DELAY [seconds]
# Needs a Gitea 1.27.3 binary in GITEA, and stale-reads and gtdrive in BIN.
set -euo pipefail
pair=$1 out=$2 seed=$3 delay=$4 secs=${5:-20}
bin=${BIN:-/tmp} gitea=${GITEA:-/tmp/apps/gitea}
here=$(cd "$(dirname "$0")" && pwd)
A="host=$pair port=5601 user=postgres dbname=postgres"
P="host=$pair port=5601 user=postgres dbname=gitea"
R="host=$pair port=5602 user=postgres dbname=gitea"
work=$pair/gitea
as() { if [ "$(id -u)" = 0 ]; then runuser -u postgres -- "$@"; else "$@"; fi; }
mkdir -p "$out"
export HOME=$work USER=postgres GITEA_WORK_DIR=$work NO_PROXY=127.0.0.1
if ! psql "$A" -Atc "select 1 from pg_database where datname='gitea'" | grep -q 1; then
  psql "$A" -qc "create database gitea"
  as mkdir -p "$work"
  for port in 5601 6543; do
    host=$([ $port = 5601 ] && echo "$pair" || echo 127.0.0.1:6543)
    as tee "$work/$port.ini" >/dev/null <<INI
RUN_USER = postgres
WORK_PATH = $work
[server]
HTTP_ADDR = 127.0.0.1
HTTP_PORT = 3111
DISABLE_SSH = true
OFFLINE_MODE = true
[database]
DB_TYPE = postgres
HOST = $([ $port = 5601 ] && echo "$pair/.s.PGSQL.5601" || echo "$host")
NAME = gitea
USER = postgres
SSL_MODE = disable
[security]
INSTALL_LOCK = true
SECRET_KEY = bench-only
[service]
DISABLE_REGISTRATION = true
[log]
LEVEL = Error
INI
  done
  sed -i "s|^HOST = .*|HOST = $pair:5601|" "$work/5601.ini"
  as "$gitea" -c "$work/5601.ini" migrate >"$out/migrate.txt" 2>&1
  as "$gitea" -c "$work/5601.ini" admin user create --admin --username root1 --password secret-pass-123 --email root1@example.com --must-change-password=false >>"$out/migrate.txt" 2>&1
fi
"$here/pair.sh" delay "$pair" "$delay"
sleep 2
from=$(( $(stat -c %s "$pair/log/primary.json") + 1 ))
"$bin/stale-reads" proxy -v --primary "$P" --replica "$R" --listen 127.0.0.1:6543 \
  --observed "$out/observed.csv" --lag-trace "$out/lag.csv" 2>"$out/proxy.txt" &
px=$!
sleep 1
(cd "$work" && as "$gitea" -c "$work/6543.ini" web) >"$out/gitea.txt" 2>&1 &
app=$!
for _ in $(seq 40); do curl -sf -o /dev/null http://127.0.0.1:3111/api/v1/version && break; kill -0 $app || break; sleep 0.5; done
"$bin/gtdrive" -seed "$seed" -for "${secs}s" || true
pkill -f "$work/6543.ini" || true; wait $app || true
kill -INT $px; wait $px
psql "$P" -qc analyze
"$bin/stale-reads" catalog --db "$P" >"$out/catalog.json"
tail -c +"$from" "$pair/log/primary.json" >"$out/primary.json"
"$bin/stale-reads" validate --queries --database gitea --catalog "$out/catalog.json" --observed "$out/observed.csv" --lag-trace "$out/lag.csv" "$out/primary.json"
