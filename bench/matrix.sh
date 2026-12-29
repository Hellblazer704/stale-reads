#!/usr/bin/env bash
# Every run behind docs/results.md: bench/matrix.sh PAIR_DIR OUT_DIR. About nine minutes.
# Each line is APP SEED REPLICA_DELAY [shop flags]. The seeds were not used while
# the tool was being written.
set -uo pipefail
pair=$1 out=$2
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$out"
while read -r app seed delay flags; do
  d=$out/$app-$seed-$delay${flags:+-burst}
  "$here/$app.sh" "$pair" "$d" "$seed" "$delay" 20 $flags >"$d.txt" 2>&1 </dev/null
  db=$app; [ "$app" = shop ] && db=postgres
  common=(--json --database "$db" --catalog "$d/catalog.json" --observed "$d/observed.csv")
  "${BIN:-/tmp}/stale-reads" validate "${common[@]}" --lag-trace "$d/lag.csv" "$d/primary.json" >"$d.trace.json"
  # The same, told only the configured delay: what a forecast would know.
  [ "$delay" = 0 ] || "${BIN:-/tmp}/stale-reads" validate "${common[@]}" --lag "$delay" "$d/primary.json" >"$d.fixed.json"
  echo "$app $seed $delay $flags: $(sed -n 3p "$d.txt")"
done <<'RUNS'
shop 201 50ms
shop 202 500ms
shop 203 0 -burst
shop 204 50ms
shop 205 500ms
shop 206 0 -burst
miniflux 201 50ms
miniflux 202 200ms
miniflux 203 1s
miniflux 204 0
gitea 201 50ms
gitea 202 200ms
gitea 203 1s
gitea 204 0
RUNS
