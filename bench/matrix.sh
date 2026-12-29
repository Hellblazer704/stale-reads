#!/usr/bin/env bash
# Every run behind docs/results.md: bench/matrix.sh PAIR_DIR OUT_DIR. About fifteen minutes.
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
shop 601 50ms
shop 602 500ms
shop 603 0 -burst
shop 604 50ms
shop 605 500ms
shop 606 0 -burst
miniflux 601 50ms
miniflux 602 200ms
miniflux 603 1s
miniflux 604 0
gitea 601 50ms
gitea 602 200ms
gitea 603 1s
gitea 604 0
mlflow 601 50ms
mlflow 602 200ms
mlflow 603 1s
mlflow 604 0
RUNS
