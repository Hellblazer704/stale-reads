#!/usr/bin/env bash
# What full statement logging costs: bench/overhead.sh PAIR_DIR [seconds per run]
# pgbench with 8 clients, alternating logging off and on, five times each.
set -euo pipefail
pair=$1 secs=${2:-5}
c=(-h "$pair" -p 5601 -U postgres)
psql "${c[@]}" -Atqc "select 1 from pg_database where datname='pgbench'" | grep -q 1 || createdb "${c[@]}" pgbench
pgbench "${c[@]}" -i -s 20 -q pgbench 2>/dev/null
for kind in select-only simple-update; do
  for i in 1 2 3 4 5; do
    for log in -1 0; do
      PGOPTIONS="-c log_min_duration_statement=$log" pgbench "${c[@]}" -b $kind -M prepared -c 8 -j 4 -T "$secs" -n pgbench 2>/dev/null |
        awk -v k="$kind" -v l="$log" '/^tps/ {print k, (l == 0 ? "logged" : "off"), $3}'
    done
  done
done | sort | awk '{n[$1" "$2]++; v[$1" "$2","n[$1" "$2]] = $3}
  END {for (k in n) {m = 0; for (i = 1; i <= n[k]; i++) a[i] = v[k","i]; for (i = 1; i <= n[k]; i++) for (j = i + 1; j <= n[k]; j++) if (a[j] < a[i]) {t = a[i]; a[i] = a[j]; a[j] = t}
  printf "%s: median %.0f tps (%.0f to %.0f)\n", k, a[int((n[k] + 1) / 2)], a[1], a[n[k]]}}' | sort
