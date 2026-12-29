#!/usr/bin/env bash
# Score the recordings of bench/matrix.sh again, without repeating the runs: bench/rescore.sh OUT_DIR
set -euo pipefail
bin=${BIN:-/tmp}
score() {
  d=$1 name=$(basename "$1") db=${2}
  common=(--json --database "$db" --catalog "$d/catalog.json" --observed "$d/observed.csv")
  "$bin/stale-reads" validate "${common[@]}" --lag-trace "$d/lag.csv" "$d/primary.json" >"$d.trace.json"
  delay=$(cut -d- -f3 <<<"$name")
  [ "$delay" = 0 ] || "$bin/stale-reads" validate "${common[@]}" --lag "$delay" "$d/primary.json" >"$d.fixed.json"
}
for d in "$1"/*/; do
  d=${d%/} app=$(basename "$d" | cut -d- -f1)
  score "$d" "$([ "$app" = shop ] && echo postgres || echo "$app")" &
  [ "$(jobs -r | wc -l)" -lt 3 ] || wait -n
done
wait
