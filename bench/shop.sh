#!/usr/bin/env bash
# One validation run of the shop: bench/shop.sh PAIR_DIR OUT_DIR SEED DELAY [seconds] [shop flags]
# Needs a pair from bench/pair.sh, and stale-reads and shop on the PATH or in BIN.
set -euo pipefail
pair=$1 out=$2 seed=$3 delay=$4 secs=${5:-20}; shift $(( $# < 5 ? $# : 5 ))
bin=${BIN:-/tmp}
here=$(dirname "$0")
P="host=$pair port=5601 user=postgres dbname=postgres"
R="host=$pair port=5602 user=postgres dbname=postgres"
mkdir -p "$out"
[ -n "$("${PSQL:-psql}" "$P" -Atc "select to_regclass('filler')")" ] || "$bin/shop" -db "$P" -setup
"$here/pair.sh" delay "$pair" "$delay"
sleep 1
from=$(( $(stat -c %s "$pair/log/primary.json") + 1 ))
"$bin/stale-reads" proxy --primary "$P" --replica "$R" --listen 127.0.0.1:6543 \
  --observed "$out/observed.csv" --lag-trace "$out/lag.csv" 2>"$out/proxy.txt" &
px=$!
sleep 1
"$bin/shop" -db "host=127.0.0.1 port=6543 user=postgres dbname=postgres sslmode=disable" -seed "$seed" -for "${secs}s" "$@"
sleep 0.5
kill -INT $px; wait $px
psql "$P" -qc analyze
"$bin/stale-reads" catalog --db "$P" >"$out/catalog.json"
tail -c +"$from" "$pair/log/primary.json" >"$out/primary.json"
"$bin/stale-reads" validate --catalog "$out/catalog.json" --observed "$out/observed.csv" --lag-trace "$out/lag.csv" "$out/primary.json"
