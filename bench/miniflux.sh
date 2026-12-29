#!/usr/bin/env bash
# One validation run of Miniflux: bench/miniflux.sh PAIR_DIR OUT_DIR SEED DELAY [seconds]
# Needs: go install miniflux.app/v2@v2.3.7, and stale-reads and mfdrive in BIN.
set -euo pipefail
pair=$1 out=$2 seed=$3 delay=$4 secs=${5:-20}
bin=${BIN:-/tmp} mf=${MINIFLUX:-$(go env GOPATH)/bin/miniflux.app}
here=$(dirname "$0")
A="host=$pair port=5601 user=postgres dbname=postgres"
P="host=$pair port=5601 user=postgres dbname=miniflux"
R="host=$pair port=5602 user=postgres dbname=miniflux"
mkdir -p "$out"
psql "$A" -Atc "select 1 from pg_database where datname='miniflux'" | grep -q 1 || psql "$A" -qc "create database miniflux"
export FETCHER_ALLOW_PRIVATE_NETWORKS=1 CREATE_ADMIN=1 ADMIN_USERNAME=admin ADMIN_PASSWORD=admin123 LISTEN_ADDR=127.0.0.1:8089 NO_PROXY=127.0.0.1
DATABASE_URL="$P sslmode=disable" "$mf" -migrate >"$out/migrate.txt" 2>&1
"$here/pair.sh" delay "$pair" "$delay"
sleep 2
from=$(( $(stat -c %s "$pair/log/primary.json") + 1 ))
"$bin/stale-reads" proxy -v --primary "$P" --replica "$R" --listen 127.0.0.1:6543 \
  --observed "$out/observed.csv" --lag-trace "$out/lag.csv" 2>"$out/proxy.txt" &
px=$!
sleep 1
DATABASE_URL="host=127.0.0.1 port=6543 user=postgres dbname=miniflux sslmode=disable" "$mf" >"$out/miniflux.txt" 2>&1 &
app=$!
sleep 1.5
"$bin/mfdrive" -seed "$seed" -for "${secs}s" || true
kill $app; wait $app || true
kill -INT $px; wait $px
psql "$P" -qc analyze
"$bin/stale-reads" catalog --db "$P" >"$out/catalog.json"
tail -c +"$from" "$pair/log/primary.json" >"$out/primary.json"
"$bin/stale-reads" validate --queries --database miniflux --catalog "$out/catalog.json" --observed "$out/observed.csv" --lag-trace "$out/lag.csv" "$out/primary.json"
